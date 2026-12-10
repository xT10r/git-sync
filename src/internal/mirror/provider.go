// Package mirror incrementally reconciles a service-owned directory with a Git branch.
package mirror

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/transport"
	gitHTTP "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

type Config struct {
	URL               string
	Branch            string
	Root              string
	Username          string
	Token             string
	AuthMode          string
	SSHKeyFile        string
	SSHKeyPassphrase  string
	SSHKnownHostsFile string
}

type Result struct {
	SHA       string    `json:"sha"`
	Path      string    `json:"path"`
	Applied   bool      `json:"applied"`
	AppliedAt time.Time `json:"applied_at"`
}

// OperationError preserves the cause while exposing a safe, bounded operation label.
type OperationError struct {
	Operation string
	Cause     error
}

func (e *OperationError) Error() string { return e.Operation + ": " + e.Cause.Error() }
func (e *OperationError) Unwrap() error { return e.Cause }

type identity struct {
	Version int    `json:"version"`
	URL     string `json:"url"`
	Branch  string `json:"branch"`
}

// Provider owns root until Close. Consumers must never write inside root.
// Local application and network fetch are independently serialized; New does no network IO.
type Provider struct {
	mu        sync.Mutex
	fetchMu   sync.Mutex
	fetchRepo *git.Repository
	cfg       Config
	lock      *os.File
	repo      *git.Repository
	last      Result
	closed    bool
	sshAuth   transport.AuthMethod
	ready     atomic.Bool
	// rename is per-instance to allow deterministic file-application failures.
	rename func(string, string) error
}

func New(cfg Config) (*Provider, error) {
	if cfg.URL == "" || cfg.Root == "" || cfg.Branch == "" {
		return nil, errors.New("repository URL, branch and mirror root are required")
	}
	if err := plumbing.NewBranchReferenceName(cfg.Branch).Validate(); err != nil {
		return nil, fmt.Errorf("invalid branch: %w", err)
	}
	if cfg.AuthMode == "" {
		cfg.AuthMode = "basic"
	}
	if err := ValidateRepositoryConfig(cfg); err != nil {
		return nil, err
	}
	sshAuth, err := sshAuthentication(cfg)
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, err
	}
	cfg.Root = root
	if root == filepath.VolumeName(root)+string(os.PathSeparator) {
		return nil, errors.New("filesystem root cannot be a mirror root")
	}
	if st, err := os.Lstat(root); err == nil && (!st.IsDir() || st.Mode()&os.ModeSymlink != 0) {
		return nil, errors.New("mirror root must be a real directory")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	// #nosec G301 -- Consumers traverse the mirror root; only its owner can write, metadata is 0600.
	if err = os.MkdirAll(root, 0755); err != nil {
		return nil, err
	}
	// Refuse legacy checkouts and unrelated content before creating service data.
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	marker := filepath.Join(root, ".git-sync.json")
	markerInfo, markerErr := os.Lstat(marker)
	if markerErr != nil && !os.IsNotExist(markerErr) {
		return nil, markerErr
	}
	if markerErr == nil && (!markerInfo.Mode().IsRegular()) {
		return nil, errors.New("invalid ownership marker")
	}
	if os.IsNotExist(markerErr) {
		for _, e := range entries {
			if e.Name() != ".git-sync.lock" {
				return nil, errors.New("mirror root is not empty or owned by git-sync; use a new root")
			}
		}
	}
	lockPath := filepath.Join(root, ".git-sync.lock")
	if st, e := os.Lstat(lockPath); e == nil && !st.Mode().IsRegular() {
		return nil, errors.New("invalid root lock")
	} else if e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	// #nosec G304 -- Fixed lock name beneath operator-owned root; nonregular paths rejected above.
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockFile(lock); err != nil {
		return nil, errors.Join(fmt.Errorf("mirror root is locked or locking unsupported: %w", err), lock.Close())
	}
	p := &Provider{cfg: cfg, lock: lock, rename: os.Rename, sshAuth: sshAuth}
	ok := false
	defer func() {
		if !ok {
			// #nosec G104 -- Failed initialization already returns its cause; closing is best-effort cleanup.
			p.Close()
		}
	}()
	want := identity{Version: 2, URL: cfg.URL, Branch: cfg.Branch}
	// #nosec G304 -- Fixed ownership marker in operator-owned root, validated as regular above.
	if data, e := os.ReadFile(marker); e == nil {
		var got identity
		if e = json.Unmarshal(data, &got); e != nil || got != want {
			return nil, errors.New("mirror root belongs to a different repository/branch or format")
		}
	} else if os.IsNotExist(e) {
		data, _ := json.Marshal(want)
		if err = os.WriteFile(marker, data, 0600); err != nil {
			return nil, err
		}
	} else {
		return nil, e
	}
	for _, name := range []string{"cache", "data", "staging"} {
		path := filepath.Join(root, name)
		if st, e := os.Lstat(path); e == nil && (!st.IsDir() || st.Mode()&os.ModeSymlink != 0) {
			return nil, fmt.Errorf("invalid managed directory %s", name)
		} else if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
	}
	for _, name := range []string{"data", "staging"} {
		if err = os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
			return nil, err
		}
	}
	// #nosec G302 -- Consumers need read/traverse access to data; only the service owner may write.
	if err = os.Chmod(filepath.Join(root, "data"), 0755); err != nil {
		return nil, err
	}
	cache := filepath.Join(root, "cache")
	p.repo, err = git.PlainOpen(cache)
	if errors.Is(err, git.ErrRepositoryNotExists) {
		p.repo, err = git.PlainInit(cache, true)
		if err == nil {
			_, err = p.repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{cfg.URL}})
		}
	}
	if err != nil {
		return nil, fmt.Errorf("open Git cache: %w", err)
	}
	remote, err := p.repo.Remote("origin")
	if errors.Is(err, git.ErrRemoteNotFound) {
		// Recover an initialization interrupted between PlainInit and CreateRemote.
		remote, err = p.repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{cfg.URL}})
	}
	if err != nil {
		return nil, err
	}
	if len(remote.Config().URLs) != 1 || remote.Config().URLs[0] != cfg.URL {
		return nil, errors.New("Git cache origin differs from configured repository")
	}
	p.fetchRepo, err = git.PlainOpen(cache)
	if err != nil {
		return nil, err
	}
	if err = p.recover(); err != nil {
		return nil, err
	}
	ok = true
	return p, nil
}

func (p *Provider) auth() transport.AuthMethod {
	if p.sshAuth != nil {
		return p.sshAuth
	}
	if p.cfg.Token == "" {
		return nil
	}
	if p.cfg.AuthMode == "bearer" {
		return &gitHTTP.TokenAuth{Token: p.cfg.Token}
	}
	user := p.cfg.Username
	if user == "" {
		user = "git"
	}
	return &gitHTTP.BasicAuth{Username: user, Password: p.cfg.Token}
}

func (p *Provider) Current() Result { p.mu.Lock(); defer p.mu.Unlock(); return p.last }

// Ready reports whether data is fully applied. It never waits for network or disk IO.
func (p *Provider) Ready() bool { return p.ready.Load() }

// ErrNoCachedRevision means initial local work must wait for a successful fetch.
var ErrNoCachedRevision = errors.New("no cached revision available")

// Sync preserves the journal-first contract for serial callers. Production uses
// independent Fetch and Reconcile workers.
func (p *Provider) Sync(ctx context.Context) (Result, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Result{}, errors.New("mirror provider is closed")
	}
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return Result{}, err
	}
	pending, err := p.readJournal()
	if err != nil {
		p.mu.Unlock()
		return Result{}, err
	}
	if pending != nil {
		result, err := p.apply(ctx, *pending)
		p.mu.Unlock()
		return result, err
	}
	p.mu.Unlock()
	sha, err := p.Fetch(ctx)
	if err != nil {
		p.mu.Lock()
		_ = p.refreshReadiness(ctx)
		p.mu.Unlock()
		return Result{}, err
	}
	return p.Reconcile(ctx, sha)
}

// Fetch publishes a target only after all required objects have been fetched.
// Its separate storage handle never races the local handle's mutable indexes.
func (p *Provider) Fetch(ctx context.Context) (string, error) {
	p.fetchMu.Lock()
	defer p.fetchMu.Unlock()
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return "", errors.New("mirror provider is closed")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ref := plumbing.NewBranchReferenceName(p.cfg.Branch)
	remoteRef := plumbing.ReferenceName("refs/remotes/origin/" + p.cfg.Branch)
	options := &git.FetchOptions{RemoteName: "origin", RefSpecs: []config.RefSpec{config.RefSpec("+" + ref.String() + ":" + remoteRef.String())}, Auth: p.auth(), Tags: git.NoTags, Force: true}
	if p.sshAuth != nil {
		var cleanup func()
		options.ProxyOptions, cleanup = sshContextProxy(ctx)
		defer cleanup()
	}
	err := p.fetchRepo.FetchContext(ctx, options)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return "", &OperationError{Operation: "fetch", Cause: err}
	}
	target, err := p.fetchRepo.Reference(remoteRef, true)
	if err != nil {
		return "", &OperationError{Operation: "fetch", Cause: err}
	}
	return target.Hash().String(), nil
}

// Reconcile repairs data from immutable cached objects without contacting origin.
// A pending journal always wins over the requested target.
func (p *Provider) Reconcile(ctx context.Context, sha string) (Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return Result{}, errors.New("mirror provider is closed")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	// go-git's pack index is per storage instance. Discover packs written by Fetch.
	p.repo.Storer.(*filesystem.Storage).Reindex()
	pending, err := p.readJournal()
	if err != nil {
		return Result{}, err
	}
	if pending != nil {
		return p.apply(ctx, *pending)
	}
	if sha == "" {
		sha = p.last.SHA
	}
	if sha == "" {
		return Result{}, ErrNoCachedRevision
	}
	if !plumbing.IsHash(sha) {
		return Result{}, errors.New("invalid target SHA")
	}
	return p.apply(ctx, journal{BaseSHA: p.last.SHA, TargetSHA: sha})
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}
func writeFile(ctx context.Context, r io.Reader, path string, mode filemode.FileMode) error {
	reader := bufio.NewReader(r)
	prefix, _ := reader.Peek(128)
	if strings.HasPrefix(string(prefix), "version https://git-lfs.github.com/spec/v1") {
		return errors.New("Git LFS objects are not supported")
	}
	// #nosec G301 -- Published Git directories are readable by consumers; only owner can write.
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	perm := os.FileMode(0644)
	if mode == filemode.Executable {
		perm = 0755
	}
	// #nosec G304 -- Caller constructs path under owned staging using validated safeGitPath entries.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, contextReader{ctx, reader})
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
func (p *Provider) Close() error {
	p.fetchMu.Lock()
	defer p.fetchMu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	return p.lock.Close()
}
