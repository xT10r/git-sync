//go:build linux || darwin || freebsd

package mirror

import (
	"context"
	"fmt"
	git "github.com/go-git/go-git/v5"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"git-sync/internal/testutil"
)

func BenchmarkUnchangedMirror(b *testing.B) {
	remote := testutil.NewRemote(b)
	remote.Commit("config", "v1")
	p, err := New(Config{URL: remote.Path, Branch: "master", Root: filepath.Join(b.TempDir(), "root")})
	if err != nil {
		b.Fatal(err)
	}
	defer p.Close()
	if _, err = p.Sync(context.Background()); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, err := p.Sync(context.Background())
		if err != nil || r.Applied {
			b.Fatalf("unexpected no-op: %+v %v", r, err)
		}
	}
}

// BenchmarkCached64MiB measures local verification independently of the network.
func BenchmarkCached64MiB(b *testing.B) {
	remote := testutil.NewRemote(b)
	remote.Commit("large", strings.Repeat("x", 64<<20))
	p, err := New(Config{URL: remote.Path, Branch: "master", Root: filepath.Join(b.TempDir(), "root")})
	if err != nil {
		b.Fatal(err)
	}
	defer p.Close()
	if _, err = p.Sync(context.Background()); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(64 << 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := p.Reconcile(context.Background(), "")
		if err != nil || result.Applied {
			b.Fatalf("cached verification: %+v %v", result, err)
		}
	}
}

// BenchmarkCachedSmallFiles exposes traversal/manifest costs hidden by a single blob.
func BenchmarkCachedSmallFiles(b *testing.B) {
	remote := testutil.NewRemote(b)
	for i := 0; i < 1000; i++ {
		name := filepath.Join(remote.Path, fmt.Sprintf("file-%04d", i))
		if err := os.WriteFile(name, []byte(strings.Repeat("x", 1024)), 0600); err != nil {
			b.Fatal(err)
		}
	}
	wt, err := remote.Repo.Worktree()
	if err != nil {
		b.Fatal(err)
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		b.Fatal(err)
	}
	remote.Commit("", "")
	p, err := New(Config{URL: remote.Path, Branch: "master", Root: filepath.Join(b.TempDir(), "root")})
	if err != nil {
		b.Fatal(err)
	}
	defer p.Close()
	if _, err = p.Sync(context.Background()); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(1000 * 1024)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := p.Reconcile(context.Background(), "")
		if err != nil || result.Applied {
			b.Fatalf("small-file verification: %+v %v", result, err)
		}
	}
}

// Measures local application; fixture commit/fetch is outside the timed region.
// Throughput describes the verified tree, not bytes written.
func BenchmarkIncremental64MiB(b *testing.B) {
	remote := testutil.NewRemote(b)
	remote.Commit("large", strings.Repeat("x", 64<<20))
	remote.Commit("config", "initial")
	p, err := New(Config{URL: remote.Path, Branch: "master", Root: filepath.Join(b.TempDir(), "root")})
	if err != nil {
		b.Fatal(err)
	}
	defer p.Close()
	if _, err = p.Sync(context.Background()); err != nil {
		b.Fatal(err)
	}
	before, err := os.Stat(filepath.Join(p.cfg.Root, "data", "large"))
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(64 << 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		remote.Commit("config", strconv.Itoa(i))
		target, err := p.Fetch(context.Background())
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		result, err := p.Reconcile(context.Background(), target)
		if err != nil || !result.Applied {
			b.Fatalf("incremental apply: %+v %v", result, err)
		}
	}
	b.StopTimer()
	after, err := os.Stat(filepath.Join(p.cfg.Root, "data", "large"))
	if err != nil || !os.SameFile(before, after) {
		b.Fatalf("unchanged large blob rewritten: %v", err)
	}
}
