//go:build linux || darwin || freebsd

package syncer

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"git-sync/internal/mirror"
	"git-sync/internal/testutil"
	"github.com/prometheus/client_golang/prometheus"
)

func TestRepeatedRealRepositoryLifecycleReleasesWorkers(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("config", "fixture")
	cfg := mirror.Config{URL: remote.Path, Branch: "master", Root: filepath.Join(t.TempDir(), "root")}
	runCycle := func() {
		t.Helper()
		p, err := mirror.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		s, err := New(p, time.Second, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)), prometheus.NewRegistry())
		if err != nil {
			p.Close()
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Run(ctx) }()
		deadline := time.Now().Add(2 * time.Second)
		for s.Status().LastLocalSuccess.IsZero() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		success := !s.Status().LastLocalSuccess.IsZero()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("canceled service retained a worker")
		}
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
		if !success {
			t.Fatal("cycle never reconciled")
		}
	}
	// Warm library/metrics caches before measuring retained growth.
	for i := 0; i < 5; i++ {
		runCycle()
	}
	runtime.GC()
	beforeG := runtime.NumGoroutine()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < 50; i++ {
		runCycle()
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	afterG := runtime.NumGoroutine()
	t.Logf("50 lifecycle cycles: goroutines %d -> %d; post-GC heap bytes %d -> %d", beforeG, afterG, before.HeapAlloc, after.HeapAlloc)
	if afterG > beforeG+2 {
		t.Fatalf("workers retained after cancellation: %d -> %d", beforeG, afterG)
	}
	// A generous bound detects retained per-service registries/repositories without
	// confusing allocator/runtime variation with proof of a leak.
	if after.HeapAlloc > before.HeapAlloc+(8<<20) {
		t.Fatalf("retained heap grew >8MiB: %d -> %d", before.HeapAlloc, after.HeapAlloc)
	}
}
