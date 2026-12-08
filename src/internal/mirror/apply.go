package mirror

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// Both revisions remain in the Git cache until application has finished. A
// replay rebuilds exactly this diff, regardless of which renames already ran.
type journal struct {
	BaseSHA   string `json:"base_sha"`
	TargetSHA string `json:"target_sha"`
}

type entry struct {
	Hash plumbing.Hash
	Mode filemode.FileMode
}

func (p *Provider) recover() error {
	var state Result
	ok, err := p.readJSON("state.json", &state)
	if err != nil {
		return err
	}
	if ok {
		if !plumbing.IsHash(state.SHA) || state.AppliedAt.IsZero() {
			return errors.New("invalid mirror state")
		}
		state.Path = filepath.Join(p.cfg.Root, "data")
		state.Applied = false
		p.last = state
	}
	pending, err := p.readJournal()
	if err != nil {
		return err
	}
	if pending == nil {
		if err := p.clearStaging(); err != nil {
			return err
		}
	}
	p.ready.Store(false)
	if ok && pending == nil {
		if err := p.refreshReadiness(context.Background()); err != nil {
			return fmt.Errorf("verify recovered data: %w", err)
		}
	}
	// Metadata writes may have been interrupted before their atomic rename.
	entries, err := os.ReadDir(p.cfg.Root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".metadata-") {
			if !e.Type().IsRegular() {
				return errors.New("invalid temporary metadata file")
			}
			if err := os.Remove(filepath.Join(p.cfg.Root, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *Provider) readJSON(name string, value any) (bool, error) {
	path := filepath.Join(p.cfg.Root, name)
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, fmt.Errorf("invalid %s", name)
	}
	// #nosec G304 -- Fixed internal metadata name under owned root; regular file checked above.
	b, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, value); err != nil {
		return false, fmt.Errorf("decode %s: %w", name, err)
	}
	return true, nil
}

func (p *Provider) readJournal() (*journal, error) {
	var j journal
	ok, err := p.readJSON("journal.json", &j)
	if err != nil || !ok {
		return nil, err
	}
	if !plumbing.IsHash(j.TargetSHA) || (j.BaseSHA != "" && !plumbing.IsHash(j.BaseSHA)) ||
		(p.last.SHA != j.BaseSHA && p.last.SHA != j.TargetSHA) {
		return nil, errors.New("invalid application journal")
	}
	return &j, nil
}

// Metadata is replaced atomically too. Temporary files are never Git entries.
func (p *Provider) writeJSON(name string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(p.cfg.Root, ".metadata-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(p.cfg.Root, name))
}

func safeGitPath(name string) bool {
	clean := filepath.FromSlash(name)
	return name != "" && !strings.Contains(name, "\\") && !filepath.IsAbs(clean) &&
		filepath.VolumeName(clean) == "" && filepath.Clean(clean) == clean && clean != "." &&
		clean != ".." && !strings.HasPrefix(clean, ".."+string(os.PathSeparator))
}

func (p *Provider) files(ctx context.Context, sha string) (map[string]entry, error) {
	files := make(map[string]entry)
	if sha == "" {
		return files, nil
	}
	commit, err := p.repo.CommitObject(plumbing.NewHash(sha))
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	walker := object.NewTreeWalker(tree, true, nil)
	defer walker.Close()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name, e, err := walker.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if !safeGitPath(name) {
			return nil, errors.New("unsafe Git path")
		}
		if e.Mode == filemode.Dir {
			continue
		}
		if e.Mode != filemode.Regular && e.Mode != filemode.Executable {
			return nil, fmt.Errorf("unsupported Git file mode for %s: %s (symlinks and submodules are not supported)", name, e.Mode)
		}
		files[name] = entry{e.Hash, e.Mode}
	}
}

// All mutation paths stay inside service-owned real directories. Consumers
// Staging and metadata are private; external data drift is reconciled separately.
func (p *Provider) clearStaging() error {
	path := filepath.Join(p.cfg.Root, "staging")
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid staging directory")
	}
	children, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := os.RemoveAll(filepath.Join(path, child.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (p *Provider) prepare(ctx context.Context, changed []string, target map[string]entry) ([]string, error) {
	if err := p.clearStaging(); err != nil {
		return nil, err
	}
	for _, name := range changed {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e := target[name]
		blob, err := p.repo.BlobObject(e.Hash)
		if err != nil {
			return nil, err
		}
		r, err := blob.Reader()
		if err != nil {
			return nil, err
		}
		err = writeFile(ctx, r, filepath.Join(p.cfg.Root, "staging", filepath.FromSlash(name)), e.Mode)
		closeErr := r.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	return changed, nil
}

// dataPath rejects symlink traversal, including the data root itself. A regular
// file ancestor means a deletion already completed its file/directory transition.
func (p *Provider) dataPath(name string) (string, error) {
	if name != "" && !safeGitPath(name) {
		return "", errors.New("unsafe data path")
	}
	path := filepath.Join(p.cfg.Root, "data")
	parts := []string{""}
	if name != "" {
		parts = append(parts, strings.Split(filepath.FromSlash(name), string(os.PathSeparator))...)
	}
	for i, part := range parts {
		path = filepath.Join(path, part)
		st, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return filepath.Join(p.cfg.Root, "data", filepath.FromSlash(name)), nil
		}
		if err != nil {
			return "", err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("symlink in data path")
		}
		if i < len(parts)-1 && !st.IsDir() {
			return "", syscall.ENOTDIR
		}
		if i == 0 && !st.IsDir() {
			return "", errors.New("invalid data directory")
		}
	}
	return path, nil
}

func (p *Provider) apply(ctx context.Context, j journal) (result Result, err error) {
	old, err := p.files(ctx, j.BaseSHA)
	if err != nil {
		p.ready.Store(false)
		return Result{}, &OperationError{Operation: "prepare", Cause: err}
	}
	target, err := p.files(ctx, j.TargetSHA)
	if err != nil {
		if pending, journalErr := p.readJournal(); journalErr == nil && pending == nil {
			_ = p.refreshReadiness(ctx)
		}
		return Result{}, &OperationError{Operation: "prepare", Cause: err}
	}
	plan, err := p.inspectData(ctx, old, target)
	if err != nil {
		p.ready.Store(false)
		return Result{}, &OperationError{Operation: "inspect", Cause: err}
	}
	pending, err := p.readJournal()
	if err != nil {
		return Result{}, err
	}
	if pending == nil {
		p.ready.Store(p.last.SHA != "" && plan.baselineClean)
	}
	if pending == nil && p.last.SHA == j.TargetSHA && len(plan.changed) == 0 && len(plan.remove) == 0 && !plan.missingRoot {
		r := p.last
		r.Applied = false
		p.ready.Store(true)
		return r, nil
	}
	changed, err := p.prepare(ctx, plan.changed, target)
	if err != nil {
		// Preparation cannot change data. A pending journal survives for retry.
		_ = p.clearStaging()
		return Result{}, &OperationError{Operation: "prepare", Cause: err}
	}
	if err := ctx.Err(); err != nil {
		_ = p.clearStaging()
		return Result{}, err
	}
	if err := p.writeJSON("journal.json", j); err != nil {
		_ = p.clearStaging()
		return Result{}, &OperationError{Operation: "journal", Cause: err}
	}
	p.ready.Store(false)
	defer func() {
		if err != nil {
			err = &OperationError{Operation: "apply", Cause: err}
		}
	}()
	// Recreate an externally removed data directory only after staging succeeds.
	// #nosec G301 -- Owned published directory needs consumer read/traverse access; only owner writes.
	if err := os.Mkdir(filepath.Join(p.cfg.Root, "data"), 0755); err != nil && !os.IsExist(err) {
		return Result{}, err
	}
	if err := p.removeLocalEntries(ctx, plan.remove); err != nil {
		return Result{}, err
	}
	for _, name := range changed {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		dest, err := p.dataPath(name)
		if err != nil {
			return Result{}, err
		}
		if st, err := os.Lstat(dest); err == nil && st.IsDir() {
			if err := os.Remove(dest); err != nil {
				return Result{}, err
			}
		} else if err != nil && !os.IsNotExist(err) {
			return Result{}, err
		}
		// #nosec G301 -- Published directories are readable by consumers; only owner can write.
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return Result{}, err
		}
		if err := p.rename(filepath.Join(p.cfg.Root, "staging", filepath.FromSlash(name)), dest); err != nil {
			return Result{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := p.clearStaging(); err != nil {
		return Result{}, err
	}
	result = Result{SHA: j.TargetSHA, Path: filepath.Join(p.cfg.Root, "data"), Applied: true, AppliedAt: time.Now().UTC()}
	if err := p.writeJSON("state.json", result); err != nil {
		return Result{}, err
	}
	// A journal left after state replacement is replayable using its original
	// base, including when the state already names the target.
	if err := os.Remove(filepath.Join(p.cfg.Root, "journal.json")); err != nil {
		return Result{}, err
	}
	p.last = result
	p.ready.Store(true)
	return result, nil
}
