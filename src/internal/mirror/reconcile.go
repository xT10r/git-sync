package mirror

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
)

// reconciliation describes differences between actual data and the selected Git
// tree. Correct files keep their inode; only wrong/missing files are staged.
type reconciliation struct {
	changed       []string
	remove        []string
	baselineClean bool
	missingRoot   bool
}

func treeDirectories(files map[string]entry) map[string]bool {
	dirs := map[string]bool{".": true}
	for name := range files {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	return dirs
}

func (p *Provider) inspectData(ctx context.Context, baseline, target map[string]entry) (reconciliation, error) {
	plan := reconciliation{baselineClean: true}
	dataPath, err := p.dataPath("")
	if err != nil {
		return plan, err
	}
	root, err := os.OpenRoot(dataPath)
	if os.IsNotExist(err) {
		plan.baselineClean, plan.missingRoot = false, true
		for name := range target {
			plan.changed = append(plan.changed, name)
		}
		sort.Strings(plan.changed)
		return plan, nil
	}
	if err != nil {
		return plan, err
	}
	defer root.Close()
	beforeDirs, targetDirs := treeDirectories(baseline), treeDirectories(target)
	actual := make(map[string]entry)
	// Reuse one read buffer for the serial walk instead of allocating 32KiB per file.
	buffer := make([]byte, 32*1024)
	removedDirs := make(map[string]bool)
	hasRemovedParent := func(name string) bool {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if removedDirs[dir] {
				return true
			}
		}
		return false
	}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if name == "." {
			return nil
		}
		if !filepath.IsLocal(filepath.FromSlash(name)) || name == "." {
			return errors.New("unsafe local data path")
		}
		if d.IsDir() {
			if !beforeDirs[name] {
				plan.baselineClean = false
			}
			if !targetDirs[name] && !hasRemovedParent(name) {
				plan.remove = append(plan.remove, name)
				removedDirs[name] = true
			}
			// Unknown trees need removal, not traversal or hashing.
			if !beforeDirs[name] && !targetDirs[name] {
				return fs.SkipDir
			}
			return nil
		}
		_, exists := target[name]
		previous, wasTracked := baseline[name]
		if !exists || !d.Type().IsRegular() {
			if !hasRemovedParent(name) {
				plan.remove = append(plan.remove, name)
			}
		}
		if !d.Type().IsRegular() {
			plan.baselineClean = false
			return nil // WalkDir never follows a symlink into another tree.
		}
		if !exists && !wasTracked {
			plan.baselineClean = false
			return nil
		}
		f, err := root.Open(name)
		if os.IsNotExist(err) || os.IsPermission(err) {
			plan.baselineClean = false
			return nil // Stage a replacement from Git instead of trusting unreadable data.
		}
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err != nil {
			return errors.Join(err, f.Close())
		}
		if !info.Mode().IsRegular() {
			return errors.Join(errors.New("local file type changed during inspection"), f.Close())
		}
		mode := filemode.Regular
		if info.Mode().Perm()&0111 != 0 {
			mode = filemode.Executable
		}
		hash := plumbing.NewHasher(plumbing.BlobObject, info.Size())
		count, copyErr := io.CopyBuffer(hash, contextReader{ctx, f}, buffer)
		if err := errors.Join(copyErr, f.Close()); err != nil {
			return err
		}
		if count != info.Size() {
			return errors.New("local file size changed during inspection")
		}
		found := entry{Hash: hash.Sum(), Mode: mode}
		actual[name] = found
		if !wasTracked || found != previous {
			plan.baselineClean = false
		}
		return nil
	})
	if err != nil {
		return plan, err
	}
	for name, wanted := range baseline {
		if found, ok := actual[name]; !ok || found != wanted {
			plan.baselineClean = false
		}
	}
	for name, wanted := range target {
		if found, ok := actual[name]; !ok || found != wanted {
			plan.changed = append(plan.changed, name)
		}
	}
	sort.Strings(plan.changed)
	sort.Strings(plan.remove)
	return plan, nil
}

func (p *Provider) refreshReadiness(ctx context.Context) error {
	if p.last.SHA == "" {
		p.ready.Store(false)
		return nil
	}
	files, err := p.files(ctx, p.last.SHA)
	if err != nil {
		p.ready.Store(false)
		return err
	}
	plan, err := p.inspectData(ctx, files, files)
	p.ready.Store(err == nil && plan.baselineClean)
	return err
}

// Remove only selected entries beneath the owned data root. Root.RemoveAll does
// not follow links out of that root and never receives "." or metadata paths.
func (p *Provider) removeLocalEntries(ctx context.Context, names []string) error {
	dataPath, err := p.dataPath("")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dataPath)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !filepath.IsLocal(filepath.FromSlash(name)) || name == "." {
			return errors.New("unsafe local removal path")
		}
		if err := root.RemoveAll(filepath.FromSlash(name)); err != nil {
			return err
		}
	}
	return nil
}
