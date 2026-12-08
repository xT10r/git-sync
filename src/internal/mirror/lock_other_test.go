//go:build !linux && !darwin && !freebsd

package mirror

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnsupportedPlatformDoesNotInitializeRepository(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	p, err := New(Config{URL: "https://example.invalid/repo", Branch: "main", Root: root})
	if p != nil || err == nil || !strings.Contains(err.Error(), "locking unsupported") {
		t.Fatalf("expected explicit unsupported-platform error, got %v, %v", p, err)
	}
	for _, name := range []string{".git-sync.json", "cache", "data", "staging", "state.json", "journal.json"} {
		if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("unsupported platform initialized %s: %v", name, err)
		}
	}
}
