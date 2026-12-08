package mirror

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/transport/http"
)

func TestAuth(t *testing.T) {
	p := &Provider{cfg: Config{Token: "secret", Username: "user", AuthMode: "basic"}}
	a, ok := p.auth().(*http.BasicAuth)
	if !ok || a.Username != "user" || a.Password != "secret" {
		t.Fatal("bad Basic config")
	}
	p.cfg.AuthMode = "bearer"
	if _, ok = p.auth().(*http.TokenAuth); !ok {
		t.Fatal("bad Bearer config")
	}
	p.cfg.Token = ""
	if p.auth() != nil {
		t.Fatal("anonymous auth must be nil")
	}
}

func TestCredentialURLsRejectedBeforeFilesystemAccess(t *testing.T) {
	for _, url := range []string{
		"http://example.invalid/repo.git", "https://user:secret@example.invalid/repo.git",
		"https://example.invalid/repo.git?token=secret", "https://example.invalid/repo.git#secret",
	} {
		t.Run(url, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "must-not-exist")
			_, err := New(Config{URL: url, Root: root, Branch: "main", Token: "secret"})
			if err == nil {
				t.Fatal("unsafe credentials accepted")
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatal("error leaks credentials")
			}
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Fatal("invalid config touched filesystem")
			}
		})
	}
}
