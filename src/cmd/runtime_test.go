//go:build linux || darwin || freebsd

package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git-sync/internal/testutil"
)

func TestCanceledRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var output bytes.Buffer
	code := run(ctx, []string{"--repo-url=https://example.invalid/repo", "--local-path=" + t.TempDir()}, emptyEnv, &output)
	if code != 0 {
		t.Fatalf("canceled run exit=%d: %s", code, output.String())
	}
}

func TestRunAppliesAndStops(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("config", "v1")
	root := filepath.Join(t.TempDir(), "root")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"--repo-url=" + remote.Path, "--repo-branch=master", "--local-path=" + root, "--sync-interval=1h"}, emptyEnv, io.Discard)
	}()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		if data, err := os.ReadFile(filepath.Join(root, "data", "config")); err == nil && string(data) == "v1" {
			break
		}
		select {
		case code := <-done:
			t.Fatalf("early exit %d", code)
		case <-timer.C:
			t.Fatal("data not applied")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatal(code)
		}
	case <-time.After(time.Second):
		t.Fatal("process did not stop")
	}
}
func TestBindError(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	remote := testutil.NewRemote(t)
	remote.Commit("config", "v1")
	code := run(context.Background(), []string{"--repo-url=" + remote.Path, "--repo-branch=master", "--local-path=" + t.TempDir(), "--http-server-addr=" + listener.Addr().String(), "--http-auth-token=test-token"}, emptyEnv, io.Discard)
	if code != 1 {
		t.Fatal("bind failure exit:", code)
	}
}
