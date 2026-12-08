//go:build linux || darwin || freebsd

package mirror

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git-sync/internal/testutil"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

func commitBulk(t *testing.T, r *testutil.Remote) plumbing.Hash {
	t.Helper()
	wt, err := r.Repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err = wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	return r.Commit("", "")
}
func bulkWrite(t *testing.T, root, name, text string) {
	t.Helper()
	dst := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func assertBulkTree(t *testing.T, root string, want map[string]string) {
	t.Helper()
	seen := 0
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name == root {
				return nil
			}
			rel, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			prefix := filepath.ToSlash(rel) + "/"
			for expected := range want {
				if strings.HasPrefix(expected, prefix) {
					return nil
				}
			}
			return fmt.Errorf("extra directory %s", rel)
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		expected, ok := want[filepath.ToSlash(rel)]
		if !ok {
			return fmt.Errorf("extra file %s", rel)
		}
		content, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if string(content) != expected {
			return fmt.Errorf("wrong content %s", rel)
		}
		seen++
		return nil
	})
	if err != nil || seen != len(want) {
		t.Fatalf("tree mismatch: files=%d expected=%d err=%v", seen, len(want), err)
	}
}
func assertCleanApplication(t *testing.T, p *Provider) {
	t.Helper()
	if !p.Ready() {
		t.Fatal("completed data not ready")
	}
	if _, err := os.Lstat(filepath.Join(p.cfg.Root, "journal.json")); !os.IsNotExist(err) {
		t.Fatalf("journal retained: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(p.cfg.Root, "staging"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("staging retained: %v %v", entries, err)
	}
}

func TestBulkReconciliation1000Files(t *testing.T) {
	remote := testutil.NewRemote(t)
	for i := 0; i < 1000; i++ {
		bulkWrite(t, remote.Path, fmt.Sprintf("tree/f-%04d", i), fmt.Sprintf("original-%04d", i))
	}
	commitBulk(t, remote)
	p, cfg := provider(t, remote, "master")
	ctx := context.Background()
	if _, err := p.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(cfg.Root, "data")
	kept := make(map[string]os.FileInfo)
	for i := 0; i < 250; i++ {
		name := fmt.Sprintf("tree/f-%04d", i)
		info, err := os.Stat(filepath.Join(data, name))
		if err != nil {
			t.Fatal(err)
		}
		kept[name] = info
	}
	want := make(map[string]string)
	for i := 0; i < 1000; i++ {
		name := fmt.Sprintf("tree/f-%04d", i)
		switch {
		case i < 250:
			want[name] = fmt.Sprintf("original-%04d", i)
		case i < 500:
			want[name] = fmt.Sprintf("changed-%04d", i)
			bulkWrite(t, remote.Path, name, want[name])
		case i < 750:
			if err := os.Remove(filepath.Join(remote.Path, name)); err != nil {
				t.Fatal(err)
			}
		default:
			moved := fmt.Sprintf("moved/f-%04d", i)
			want[moved] = fmt.Sprintf("original-%04d", i)
			bulkWrite(t, remote.Path, moved, want[moved])
			if err := os.Remove(filepath.Join(remote.Path, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 1000; i < 1250; i++ {
		name := fmt.Sprintf("added/f-%04d", i)
		want[name] = fmt.Sprintf("added-%04d", i)
		bulkWrite(t, remote.Path, name, want[name])
	}
	target := commitBulk(t, remote)
	replacements := 0
	p.rename = func(src, dst string) error { replacements++; return os.Rename(src, dst) }
	result, err := p.Sync(ctx)
	if err != nil || !result.Applied || result.SHA != target.String() {
		t.Fatalf("bulk sync: %+v %v", result, err)
	}
	if replacements != 750 {
		t.Fatalf("replaced %d files, expected 750", replacements)
	}
	assertBulkTree(t, data, want)
	for name, before := range kept {
		after, err := os.Stat(filepath.Join(data, name))
		if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
			t.Fatalf("unchanged file rewritten: %s %v", name, err)
		}
	}
	assertCleanApplication(t, p)
	replacements = 0
	if result, err = p.Sync(ctx); err != nil || result.Applied || replacements != 0 {
		t.Fatalf("bulk no-op: %+v %v writes=%d", result, err, replacements)
	}
	// Repair actual data without a remote SHA change.
	for i := 250; i < 260; i++ {
		if err := os.Remove(filepath.Join(data, fmt.Sprintf("tree/f-%04d", i))); err != nil {
			t.Fatal(err)
		}
	}
	for i := 260; i < 270; i++ {
		bulkWrite(t, data, fmt.Sprintf("tree/f-%04d", i), "corrupted")
	}
	bulkWrite(t, data, "extra/nested/file", "extra")
	result, err = p.Reconcile(ctx, target.String())
	if err != nil || !result.Applied || replacements != 20 {
		t.Fatalf("bulk drift repair: %+v %v replacements=%d", result, err, replacements)
	}
	assertBulkTree(t, data, want)
	assertCleanApplication(t, p)
}

func writeLargeFixture(t *testing.T, path string, value byte) [32]byte {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	writer := io.MultiWriter(f, hash)
	block := bytes.Repeat([]byte{value}, 1<<20)
	for i := 0; i < 64; i++ {
		if _, err = writer.Write(block); err != nil {
			f.Close()
			t.Fatal(err)
		}
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	var sum [32]byte
	copy(sum[:], hash.Sum(nil))
	return sum
}
func fileDigest(t *testing.T, path string) ([32]byte, int64) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, f)
	if err != nil {
		t.Fatal(err)
	}
	var sum [32]byte
	copy(sum[:], hash.Sum(nil))
	return sum, size
}
func TestLargeBlobReplacement64MiB(t *testing.T) {
	remote := testutil.NewRemote(t)
	oldDigest := writeLargeFixture(t, filepath.Join(remote.Path, "large"), 'a')
	bulkWrite(t, remote.Path, "keep", "stable")
	commitBulk(t, remote)
	p, cfg := provider(t, remote, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(cfg.Root, "data")
	initial, size := fileDigest(t, filepath.Join(data, "large"))
	if initial != oldDigest || size != 64<<20 {
		t.Fatal("initial large file differs")
	}
	keep, err := os.Stat(filepath.Join(data, "keep"))
	if err != nil {
		t.Fatal(err)
	}
	newDigest := writeLargeFixture(t, filepath.Join(remote.Path, "large"), 'b')
	target := commitBulk(t, remote)
	writes := 0
	p.rename = func(src, dst string) error { writes++; return os.Rename(src, dst) }
	result, err := p.Sync(context.Background())
	if err != nil || !result.Applied || result.SHA != target.String() || writes != 1 {
		t.Fatalf("large update: %+v %v writes=%d", result, err, writes)
	}
	actual, size := fileDigest(t, filepath.Join(data, "large"))
	if actual != newDigest || actual == oldDigest || size != 64<<20 {
		t.Fatal("large file truncated or corrupt")
	}
	after, err := os.Stat(filepath.Join(data, "keep"))
	if err != nil || !os.SameFile(keep, after) {
		t.Fatal("unchanged companion rewritten")
	}
	assertCleanApplication(t, p)
}

func TestBulkInterruptedApplyRecovers256FilesOffline(t *testing.T) {
	remote := testutil.NewRemote(t)
	for i := 0; i < 256; i++ {
		bulkWrite(t, remote.Path, fmt.Sprintf("files/%03d", i), "old")
	}
	base := commitBulk(t, remote)
	p, cfg := provider(t, remote, "master")
	if _, err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := make(map[string]string)
	for i := 0; i < 256; i++ {
		name := fmt.Sprintf("files/%03d", i)
		want[name] = fmt.Sprintf("new-%03d", i)
		bulkWrite(t, remote.Path, name, want[name])
	}
	target := commitBulk(t, remote)
	failure := errors.New("injected bulk interruption")
	writes := 0
	p.rename = func(src, dst string) error {
		if writes == 128 {
			return failure
		}
		if err := os.Rename(src, dst); err != nil {
			return err
		}
		writes++
		return nil
	}
	if _, err := p.Sync(context.Background()); !errors.Is(err, failure) {
		t.Fatalf("expected injected failure: %v", err)
	}
	if p.Ready() || p.Current().SHA != base.String() {
		t.Fatal("partial bulk apply advertised complete")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	// The source no longer advertises the branch; journal replay must stay offline.
	if err := remote.Repo.Storer.RemoveReference(plumbing.NewBranchReferenceName("master")); err != nil {
		t.Fatal(err)
	}
	recovered, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if recovered.Ready() {
		t.Fatal("pending journal ready at startup")
	}
	remaining := 0
	recovered.rename = func(src, dst string) error { remaining++; return os.Rename(src, dst) }
	result, err := recovered.Sync(context.Background())
	if err != nil || result.SHA != target.String() || remaining != 128 {
		t.Fatalf("offline bulk recovery: %+v %v remaining=%d", result, err, remaining)
	}
	assertBulkTree(t, filepath.Join(cfg.Root, "data"), want)
	assertCleanApplication(t, recovered)
}
