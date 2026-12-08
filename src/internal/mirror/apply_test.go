//go:build linux || darwin || freebsd

package mirror

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git-sync/internal/testutil"
	git "github.com/go-git/go-git/v5"
)

func TestOnlyChangedFilesAreReplaced(t *testing.T) {
	r := testutil.NewRemote(t)
	r.Commit("unchanged", strings.Repeat("large", 1024*1024))
	r.Commit("changed", "one")
	p, cfg := provider(t, r, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfg.Root, "data", "unchanged")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit("changed", "two")
	var applied []string
	p.rename = func(src, dst string) error {
		applied = append(applied, dst)
		return os.Rename(src, dst)
	}
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("unchanged file was rewritten")
	}
	if len(applied) != 1 || filepath.Base(applied[0]) != "changed" {
		t.Fatalf("applied files: %v", applied)
	}
	r.Commit("", "")
	applied = nil
	if result, err := p.Sync(context.Background()); err != nil || !result.Applied {
		t.Fatalf("same tree: %+v %v", result, err)
	}
	if len(applied) != 0 {
		t.Fatal("same tree copied files")
	}
	for _, name := range []string{"snapshots", "current", "journal.json"} {
		if _, err := os.Lstat(filepath.Join(cfg.Root, name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s: %v", name, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(cfg.Root, "staging"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("staging retained: %v %v", entries, err)
	}
}

func TestPreparationFailureDoesNotChangeData(t *testing.T) {
	r := testutil.NewRemote(t)
	first := r.Commit("a", "old")
	p, cfg := provider(t, r, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.Commit("a", "new")
	r.Commit("z-lfs", "version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 1\n")
	if _, err := p.Sync(context.Background()); err == nil {
		t.Fatal("expected preparation failure")
	}
	if !p.Ready() || p.Current().SHA != first.String() || read(t, filepath.Join(cfg.Root, "data", "a")) != "old" {
		t.Fatal("preparation changed data or readiness")
	}
	if _, err := os.Stat(filepath.Join(cfg.Root, "journal.json")); !os.IsNotExist(err) {
		t.Fatal("preparation started application")
	}
	entries, err := os.ReadDir(filepath.Join(cfg.Root, "staging"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed staging retained: %v %v", entries, err)
	}
}

func TestInterruptedApplyRecoversPinnedTargetOffline(t *testing.T) {
	for _, stopAfter := range []int{0, 1, 2} {
		t.Run(string(rune('0'+stopAfter)), func(t *testing.T) {
			r := testutil.NewRemote(t)
			r.Commit("a", "old")
			base := r.Commit("b", "old")
			p, cfg := provider(t, r, "master")
			if _, err := p.Sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			r.Commit("a", "new")
			target := r.Commit("b", "new")
			failure := errors.New("interrupted file application")
			calls := 0
			p.rename = func(src, dst string) error {
				if calls == stopAfter {
					return failure
				}
				calls++
				if err := os.Rename(src, dst); err != nil {
					return err
				}
				if calls == 2 && stopAfter == 2 {
					return failure
				}
				return nil
			}
			if _, err := p.Sync(context.Background()); !errors.Is(err, failure) {
				t.Fatalf("injected error: %v", err)
			}
			if p.Ready() || p.Current().SHA != base.String() {
				t.Fatal("partial application reported complete")
			}
			p.Close()
			r.Commit("a", "newer")
			if err := os.Rename(r.Path, r.Path+"-offline"); err != nil {
				t.Fatal(err)
			}
			defer os.Rename(r.Path+"-offline", r.Path)
			recovered, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer recovered.Close()
			if recovered.Ready() {
				t.Fatal("pending journal reported ready after restart")
			}
			// A second failure during replay must leave the same journal replayable.
			recovered.rename = func(string, string) error { return failure }
			result, err := recovered.Sync(context.Background())
			if stopAfter < 2 {
				if !errors.Is(err, failure) {
					t.Fatal(err)
				}
				recovered.rename = os.Rename
				result, err = recovered.Sync(context.Background())
			}
			// If all renames completed before the injected error, replay needs
			// only to commit metadata, without rewriting correct files.
			if err != nil || result.SHA != target.String() || !recovered.Ready() {
				t.Fatalf("offline recovery: %+v %v", result, err)
			}
			for _, name := range []string{"a", "b"} {
				if read(t, filepath.Join(cfg.Root, "data", name)) != "new" {
					t.Fatal("recovery used wrong target")
				}
			}
		})
	}
}

func TestDeletionsAndFileDirectoryTransitions(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, interrupt := range []bool{false, true} {
			t.Run(map[bool]string{false: "file-to-dir", true: "dir-to-file"}[reverse]+map[bool]string{false: "", true: "-replay"}[interrupt], func(t *testing.T) {
				r := testutil.NewRemote(t)
				old, next := "node", "node/deep/file"
				if reverse {
					old, next = next, old
				}
				r.Commit(old, "old")
				r.Commit("deleted", "gone")
				p, cfg := provider(t, r, "master")
				if _, err := p.Sync(context.Background()); err != nil {
					t.Fatal(err)
				}
				wt, _ := r.Repo.Worktree()
				if _, err := wt.Remove(old); err != nil {
					t.Fatal(err)
				}
				if _, err := wt.Remove("deleted"); err != nil {
					t.Fatal(err)
				}
				if reverse {
					if err := os.RemoveAll(filepath.Join(r.Path, "node")); err != nil {
						t.Fatal(err)
					}
				}
				r.Commit(next, "new")
				if interrupt {
					p.rename = func(src, dst string) error {
						if err := os.Rename(src, dst); err != nil {
							return err
						}
						return errors.New("stopped after rename")
					}
					if _, err := p.Sync(context.Background()); err == nil {
						t.Fatal("injection not exercised")
					}
					p.Close()
					var err error
					p, err = New(cfg)
					if err != nil {
						t.Fatal(err)
					}
					defer p.Close()
				}
				if _, err := p.Sync(context.Background()); err != nil {
					t.Fatal(err)
				}
				if read(t, filepath.Join(cfg.Root, "data", next)) != "new" {
					t.Fatal("transition failed")
				}
				if _, err := os.Stat(filepath.Join(cfg.Root, "data", "deleted")); !os.IsNotExist(err) {
					t.Fatal("deleted file retained")
				}
			})
		}
	}
}

func TestExecutableModeChange(t *testing.T) {
	r := testutil.NewRemote(t)
	r.Commit("script", "echo hello")
	p, cfg := provider(t, r, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(r.Path, "script"), 0755); err != nil {
		t.Fatal(err)
	}
	wt, _ := r.Repo.Worktree()
	if _, err := wt.Add("script"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("executable", &git.CommitOptions{Author: fixtureAuthor()}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(cfg.Root, "data", "script"))
	if err != nil || st.Mode().Perm()&0111 == 0 {
		t.Fatalf("mode: %v %v", st, err)
	}
}

func TestLegacyRootRejectedWithoutMutation(t *testing.T) {
	r := testutil.NewRemote(t)
	r.Commit("file", "one")
	cfg := Config{URL: r.Path, Branch: "master", Root: t.TempDir()}
	marker, _ := json.Marshal(identity{Version: 1, URL: cfg.URL, Branch: cfg.Branch})
	if err := os.WriteFile(filepath.Join(cfg.Root, ".git-sync.json"), marker, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(cfg.Root, "snapshots"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg); err == nil {
		t.Fatal("legacy root silently migrated")
	}
	after, err := os.ReadFile(filepath.Join(cfg.Root, ".git-sync.json"))
	if err != nil || string(after) != string(marker) {
		t.Fatal("legacy marker changed")
	}
	if _, err := os.Stat(filepath.Join(cfg.Root, "data")); !os.IsNotExist(err) {
		t.Fatal("legacy root mutated")
	}
}

func TestRepairSymlinkInDataWithoutFollowing(t *testing.T) {
	r := testutil.NewRemote(t)
	r.Commit("dir/file", "one")
	p, cfg := provider(t, r, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.RemoveAll(filepath.Join(cfg.Root, "data", "dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(cfg.Root, "data", "dir")); err != nil {
		t.Fatal(err)
	}
	r.Commit("dir/file", "two")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(cfg.Root, "data", "dir", "file")) != "two" {
		t.Fatal("symlink not replaced with repository data")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatal("outside data modified")
	}
}

func TestReplayAfterStateWasAlreadyCommitted(t *testing.T) {
	r := testutil.NewRemote(t)
	base := r.Commit("a", "old")
	p, cfg := provider(t, r, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	wt, _ := r.Repo.Worktree()
	if _, err := wt.Remove("a"); err != nil {
		t.Fatal(err)
	}
	target := r.Commit("a/deep/file", "new")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Model interruption after state.json replacement but before journal removal.
	if err := p.writeJSON("journal.json", journal{BaseSHA: base.String(), TargetSHA: target.String()}); err != nil {
		t.Fatal(err)
	}
	p.Close()
	recovered, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if recovered.Ready() {
		t.Fatal("journal ignored because state already named target")
	}
	result, err := recovered.Sync(context.Background())
	if err != nil || !recovered.Ready() || result.SHA != target.String() {
		t.Fatalf("replay after state commit: %+v %v", result, err)
	}
	if read(t, filepath.Join(cfg.Root, "data", "a", "deep", "file")) != "new" {
		t.Fatal("replay lost target file")
	}
}

func TestCanceledApplicationLeavesReplayableJournal(t *testing.T) {
	r := testutil.NewRemote(t)
	r.Commit("a", "old")
	r.Commit("b", "old")
	p, _ := provider(t, r, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.Commit("a", "new")
	target := r.Commit("b", "new")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.rename = func(src, dst string) error {
		if err := os.Rename(src, dst); err != nil {
			return err
		}
		cancel()
		return nil
	}
	if _, err := p.Sync(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	if p.Ready() {
		t.Fatal("canceled apply reported ready")
	}
	p.rename = os.Rename
	if result, err := p.Sync(context.Background()); err != nil || result.SHA != target.String() || !p.Ready() {
		t.Fatalf("canceled recovery: %+v %v", result, err)
	}
}

func TestMissingDataDoesNotRestoreReadiness(t *testing.T) {
	r := testutil.NewRemote(t)
	r.Commit("file", "one")
	p, cfg := provider(t, r, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.Close()
	if err := os.RemoveAll(filepath.Join(cfg.Root, "data")); err != nil {
		t.Fatal(err)
	}
	recovered, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if recovered.Ready() {
		t.Fatal("missing data accepted as applied")
	}
	if _, err := recovered.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !recovered.Ready() || read(t, filepath.Join(cfg.Root, "data", "file")) != "one" {
		t.Fatal("deleted data directory was not restored")
	}
}

func TestDeletionOnlyJournalReplay(t *testing.T) {
	r := testutil.NewRemote(t)
	r.Commit("dir/a", "one")
	base := r.Commit("dir/b", "two")
	p, cfg := provider(t, r, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	wt, _ := r.Repo.Worktree()
	for _, name := range []string{"dir/a", "dir/b"} {
		if _, err := wt.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	target := r.Commit("", "")
	// Model interruption after a deletion, with the original plan journaled.
	if err := p.repo.Fetch(&git.FetchOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := p.writeJSON("journal.json", journal{BaseSHA: base.String(), TargetSHA: target.String()}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(cfg.Root, "data", "dir", "a")); err != nil {
		t.Fatal(err)
	}
	p.Close()
	recovered, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	result, err := recovered.Sync(context.Background())
	if err != nil || !recovered.Ready() || result.SHA != target.String() {
		t.Fatalf("deletion replay: %+v %v", result, err)
	}
	entries, err := os.ReadDir(filepath.Join(cfg.Root, "data"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("empty tree: %v %v", entries, err)
	}
}
