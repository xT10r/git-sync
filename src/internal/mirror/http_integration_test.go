//go:build linux || darwin || freebsd

package mirror

import (
	"context"
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"git-sync/internal/testutil"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	gitHTTP "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// Use Git's smart HTTP server so the complete fetch protocol is exercised,
// independently of the in-process file transport used by other fixtures.
func TestSmartHTTPMirrorLifecycle(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal("smart HTTP fixture requires Git:", err)
	}
	for _, mode := range []string{"anonymous", "basic", "bearer"} {
		t.Run(mode, func(t *testing.T) {
			remote := testutil.NewRemote(t)
			remote.Commit("config", "default")
			remote.Branch("release")
			first := remote.Commit("config", "one")
			remote.Branch("master") // Remote HEAD must not select the configured branch.
			backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"}, Env: []string{
				"GIT_PROJECT_ROOT=" + filepath.Dir(remote.Path), "GIT_HTTP_EXPORT_ALL=1",
			}}
			var hold atomic.Bool
			started := make(chan struct{}, 1)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				allowed := mode == "anonymous"
				if mode == "basic" {
					u, p, ok := r.BasicAuth()
					allowed = ok && u == "fixture" && p == "fixture-token"
				}
				if mode == "bearer" {
					allowed = r.Header.Get("Authorization") == "Bearer fixture-token"
				}
				if !allowed {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if hold.Load() {
					select {
					case started <- struct{}{}:
					default:
					}
					<-r.Context().Done()
					return
				}
				backend.ServeHTTP(w, r)
			}))
			defer server.Close()
			// Subtests are sequential: trust only this fixture's certificate and
			// restore the process transport before leaving the subtest.
			previous := client.Protocols["https"]
			client.InstallProtocol("https", gitHTTP.NewClient(server.Client()))
			defer client.InstallProtocol("https", previous)
			cfg := Config{URL: server.URL + "/" + filepath.Base(remote.Path) + "/.git", Branch: "release", Root: t.TempDir()}
			if mode != "anonymous" {
				cfg.AuthMode, cfg.Username, cfg.Token = mode, "fixture", "fixture-token"
			}
			p, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			result, err := p.Sync(ctx)
			if err != nil || result.SHA != first.String() || !result.Applied {
				t.Fatalf("initial HTTP fetch: %+v, %v", result, err)
			}
			dataPath := result.Path
			// Exercise clean-copy repair over the real authenticated HTTPS transport,
			// independently of the local-file fixtures.
			if err := os.Remove(filepath.Join(dataPath, "config")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dataPath, "extra"), []byte("untracked"), 0600); err != nil {
				t.Fatal(err)
			}
			repaired, err := p.Sync(ctx)
			if err != nil || !repaired.Applied || repaired.SHA != first.String() || read(t, filepath.Join(dataPath, "config")) != "one" {
				t.Fatalf("HTTPS local deletion not restored: %+v %v", repaired, err)
			}
			if _, err := os.Stat(filepath.Join(dataPath, "extra")); !os.IsNotExist(err) {
				t.Fatal("HTTPS extra file not removed")
			}
			// A stalled authenticated fetch cannot block cached local repair.
			hold.Store(true)
			fetchCtx, stopFetch := context.WithCancel(ctx)
			fetched := make(chan error, 1)
			go func() { _, err := p.Fetch(fetchCtx); fetched <- err }()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("fetch did not start")
			}
			if err := os.Remove(filepath.Join(dataPath, "config")); err != nil {
				t.Fatal(err)
			}
			repairCtx, stopRepair := context.WithTimeout(ctx, time.Second)
			local, repairErr := p.Reconcile(repairCtx, first.String())
			stopRepair()
			stopFetch()
			if repairErr != nil || !local.Applied || read(t, filepath.Join(dataPath, "config")) != "one" {
				t.Fatalf("blocked fetch prevented cached repair: %+v %v", local, repairErr)
			}
			select {
			case err := <-fetched:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("fetch cancellation: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("fetch cancellation blocked")
			}
			hold.Store(false)
			remote.Branch("release")
			second := remote.Commit("config", "two")
			remote.Branch("master")
			if mode != "anonymous" {
				p.cfg.Token = "wrong-token"
				if _, err := p.Sync(ctx); err == nil {
					t.Fatal("invalid credentials accepted")
				}
				if p.Current().SHA != first.String() || read(t, filepath.Join(cfg.Root, "data", "config")) != "one" {
					t.Fatal("authentication failure changed last-good")
				}
				p.cfg.Token = cfg.Token
			}
			target, fetchErr := p.Fetch(ctx)
			if fetchErr != nil {
				t.Fatal(fetchErr)
			}
			result, err = p.Reconcile(ctx, target)
			if err != nil || result.SHA != second.String() || !result.Applied {
				t.Fatalf("HTTP update: %+v, %v", result, err)
			}
			if result.Path != dataPath || read(t, filepath.Join(dataPath, "config")) != "two" {
				t.Fatal("HTTP update did not update the stable data directory")
			}
			result, err = p.Sync(ctx)
			if err != nil || result.Applied || result.SHA != second.String() {
				t.Fatalf("HTTP no-op: %+v, %v", result, err)
			}
		})
	}
}
