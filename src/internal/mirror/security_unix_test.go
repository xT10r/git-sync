//go:build linux

package mirror

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"git-sync/internal/testutil"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestSecurityGitTreeCannotEscape(t *testing.T) {
	for _, name := range []string{"../canary", "../../canary", "/canary", `dir\canary`, "dir/../../canary"} {
		t.Run(name, func(t *testing.T) {
			remote := testutil.NewRemote(t)
			sha := remote.Commit("config", "good")
			p, cfg := provider(t, remote, "master")
			if _, err := p.Sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			canary := filepath.Join(cfg.Root, "canary")
			if err := os.WriteFile(canary, []byte("outside-data"), 0600); err != nil {
				t.Fatal(err)
			}
			commit, err := p.repo.CommitObject(sha)
			if err != nil {
				t.Fatal(err)
			}
			tree, err := commit.Tree()
			if err != nil {
				t.Fatal(err)
			}
			blob := tree.Entries[0].Hash
			store := func(value interface {
				Encode(plumbing.EncodedObject) error
			}) plumbing.Hash {
				t.Helper()
				o := p.repo.Storer.NewEncodedObject()
				if err := value.Encode(o); err != nil {
					t.Fatal(err)
				}
				h, err := p.repo.Storer.SetEncodedObject(o)
				if err != nil {
					t.Fatal(err)
				}
				return h
			}
			badTree := store(&object.Tree{Entries: []object.TreeEntry{{Name: name, Mode: filemode.Regular, Hash: blob}}})
			badCommit := *commit
			badCommit.TreeHash = badTree
			badSHA := store(&badCommit)
			if _, err := p.Reconcile(context.Background(), badSHA.String()); err == nil {
				t.Fatal("unsafe Git tree accepted")
			}
			if got, err := os.ReadFile(canary); err != nil || string(got) != "outside-data" {
				t.Fatalf("canary changed: %q %v", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(cfg.Root, "data", "config")); err != nil || string(got) != "good" {
				t.Fatalf("last good data changed: %q %v", got, err)
			}
			if p.Current().SHA != sha.String() {
				t.Fatal("rejected tree changed applied revision")
			}
		})
	}
}

func TestSecurityChangingRepositoryResources(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("config", "initial")
	p, cfg := provider(t, remote, "master")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cycle := func(i int) {
		t.Helper()
		text := fmt.Sprintf("revision-%d", i)
		sha := remote.Commit("config", text)
		if result, err := p.Sync(ctx); err != nil || result.SHA != sha.String() {
			t.Fatalf("cycle %d: %+v %v", i, result, err)
		}
		if data, err := os.ReadFile(filepath.Join(cfg.Root, "data", "config")); err != nil || string(data) != text {
			t.Fatalf("wrong cycle data: %q %v", data, err)
		}
	}
	for i := 0; i < 5; i++ {
		cycle(i)
	}
	fdCount := func() int {
		t.Helper()
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	beforeFD, beforeG := fdCount(), runtime.NumGoroutine()
	for i := 5; i < 55; i++ {
		cycle(i)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	afterFD, afterG := fdCount(), runtime.NumGoroutine()
	t.Logf("50 changing revisions: FDs %d -> %d, goroutines %d -> %d, heap %d -> %d", beforeFD, afterFD, beforeG, afterG, before.HeapAlloc, after.HeapAlloc)
	if afterFD > beforeFD+4 || afterG > beforeG+4 || after.HeapAlloc > before.HeapAlloc+(16<<20) {
		t.Fatal("retained resource budget exceeded")
	}
}
