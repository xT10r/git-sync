//go:build linux || darwin || freebsd

package mirror

import (
	"context"
	"fmt"
	"git-sync/internal/testutil"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalChangesReconciledWithAndWithoutRemoteCommit(t *testing.T) {
	for _, advance := range []bool{false, true} {
		t.Run(fmt.Sprintf("remote_advance_%t", advance), func(t *testing.T) {
			remote := testutil.NewRemote(t)
			remote.Commit("config", "remote-content")
			remote.Commit("deleted-locally", "restore-me")
			p, cfg := provider(t, remote, "master")
			if _, err := p.Sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(cfg.Root, "data")
			if err := os.WriteFile(filepath.Join(data, "config"), []byte("local-corruption"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(data, "deleted-locally")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(data, "untracked-extra"), []byte("extra"), 0600); err != nil {
				t.Fatal(err)
			}
			if advance {
				remote.Commit("remote-update", "new-content")
			}
			result, err := p.Sync(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("sync returned success: applied=%t ready=%t", result.Applied, p.Ready())
			if b, err := os.ReadFile(filepath.Join(data, "config")); err != nil || string(b) != "remote-content" {
				t.Errorf("tracked edit not repaired: actual=%q err=%v", b, err)
			}
			if b, err := os.ReadFile(filepath.Join(data, "deleted-locally")); err != nil || string(b) != "restore-me" {
				t.Errorf("deleted tracked file not restored: actual=%q err=%v", b, err)
			}
			if _, err := os.Stat(filepath.Join(data, "untracked-extra")); !os.IsNotExist(err) {
				t.Errorf("extra local file not removed: err=%v", err)
			}
		})
	}
}
func TestRestartValidatesAndRepairsDirtyData(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("config", "remote-content")
	p, cfg := provider(t, remote, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfg.Root, "data", "config")
	if err := os.WriteFile(path, []byte("local-corruption"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	t.Logf("after restart before sync: ready=%t", restarted.Ready())
	result, err := restarted.Sync(context.Background())
	t.Logf("after sync: applied=%t ready=%t err=%v", result.Applied, restarted.Ready(), err)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "remote-content" {
		t.Errorf("restart did not restore clean copy: actual=%q err=%v", b, err)
	}
}

func TestLocalObstructionDoesNotBlockRemoteUpdate(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("existing", "base")
	p, cfg := provider(t, remote, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(cfg.Root, "data", "newdir")
	if err := os.WriteFile(blocker, []byte("untracked obstruction"), 0600); err != nil {
		t.Fatal(err)
	}
	remote.Commit("newdir/config", "remote-content")
	_, first := p.Sync(context.Background())
	_, retry := p.Sync(context.Background())
	t.Logf("first=%v; retry=%v; ready=%t", first, retry, p.Ready())
	if first != nil || retry != nil {
		t.Errorf("local untracked obstruction prevents convergence and recovery")
	}
	if b, err := os.ReadFile(filepath.Join(cfg.Root, "data", "newdir", "config")); err != nil || string(b) != "remote-content" {
		t.Errorf("remote addition not applied: actual=%q err=%v", b, err)
	}
}

func TestLocalExecutableModeIsRepaired(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("config", "unchanged contents")
	p, cfg := provider(t, remote, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(cfg.Root, "data", "config")
	if err := os.Chmod(name, 0755); err != nil {
		t.Fatal(err)
	}
	if result, err := p.Sync(context.Background()); err != nil || !result.Applied {
		t.Fatalf("mode repair: %+v %v", result, err)
	}
	info, err := os.Stat(name)
	if err != nil || info.Mode().Perm()&0111 != 0 {
		t.Fatalf("executable drift retained: %v", err)
	}
}

func TestInitialPreparationFailureNeverReady(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("pointer", "version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 1\n")
	p, _ := provider(t, remote, "master")
	if _, err := p.Sync(context.Background()); err == nil {
		t.Fatal("unsupported initial tree accepted")
	}
	if p.Ready() || p.Current().SHA != "" {
		t.Fatal("failed initial preparation reported ready")
	}
}

func TestRemovesLocalBackslashFilename(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("config", "remote")
	p, cfg := provider(t, remote, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(cfg.Root, "data", `extra\local`)
	if err := os.WriteFile(name, []byte("extra"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := p.Reconcile(context.Background(), "")
	if err != nil || !result.Applied {
		t.Fatalf("local filename cleanup: %+v %v", result, err)
	}
	if _, err := os.Lstat(name); !os.IsNotExist(err) {
		t.Fatal("extra filename remains")
	}
}
