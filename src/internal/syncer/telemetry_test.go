package syncer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git-sync/internal/mirror"
	"github.com/prometheus/client_golang/prometheus"
)

type capturedLogs struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (c *capturedLogs) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.Write(p)
}
func (c *capturedLogs) String() string { c.mu.Lock(); defer c.mu.Unlock(); return c.data.String() }

func TestTelemetryDistinguishesRevisionRepairAndRecovery(t *testing.T) {
	var target atomic.Value
	target.Store("cached")
	var repair, fetchFail, localFail atomic.Bool
	last := "cached" // Accessed only by the serialized local operation.
	r := &fakeRepo{
		fetch: func(ctx context.Context) (string, error) {
			if fetchFail.Load() {
				return "", errors.New("secret-transport-credential")
			}
			return target.Load().(string), nil
		},
		reconcile: func(ctx context.Context, sha string) (mirror.Result, error) {
			if localFail.Load() {
				return mirror.Result{}, errors.New("secret-filesystem-detail")
			}
			if sha == "" {
				sha = last
			}
			applied := sha != last || repair.Swap(false)
			last = sha
			return mirror.Result{SHA: sha, Applied: applied, AppliedAt: time.Now()}, nil
		},
	}
	logs := &capturedLogs{}
	reg := prometheus.NewRegistry()
	s, err := New(r, 5*time.Millisecond, time.Second, slog.New(slog.NewJSONHandler(logs, nil)), reg)
	if err != nil {
		t.Fatal(err)
	}
	running(t, s)
	eventually(t, func() bool { return !s.Status().LastSuccess.IsZero() })
	target.Store("next")
	eventually(t, func() bool {
		return strings.Contains(logs.String(), `"msg":"revision applied","sha":"next","reason":"revision_change"`)
	})
	repair.Store(true)
	eventually(t, func() bool {
		return strings.Contains(logs.String(), `"msg":"directory repaired","sha":"next","reason":"local_drift"`)
	})
	fetchFail.Store(true)
	eventually(t, func() bool { return s.Status().FetchError != "" })
	fetchFail.Store(false)
	eventually(t, func() bool { return strings.Contains(logs.String(), `"msg":"repository fetch recovered"`) })
	localFail.Store(true)
	eventually(t, func() bool { return s.Status().LocalError != "" })
	localFail.Store(false)
	eventually(t, func() bool { return strings.Contains(logs.String(), `"msg":"directory synchronization recovered"`) })
	raw := logs.String()
	if strings.Contains(raw, "secret-") {
		t.Fatal("secret exposed in logs")
	}
	if strings.Count(raw, `"msg":"revision applied"`) != 1 || strings.Count(raw, `"msg":"directory repaired"`) != 1 ||
		strings.Count(raw, `"msg":"repository fetch recovered"`) != 1 || strings.Count(raw, `"msg":"directory synchronization recovered"`) != 1 {
		t.Fatalf("duplicate/missing transition events: %s", raw)
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]float64{}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			if metric.GetCounter() != nil {
				counts[family.GetName()] += metric.GetCounter().GetValue()
			}
		}
	}
	if counts["git_sync_attempts_total"] < 4 || counts["git_sync_fetch_attempts_total"] < 2 {
		t.Fatal("operation counters absent")
	}
}

// A slow logging sink must not hold the status lock.
func TestStatusRemainsResponsiveWhileLogDeliveryBlocks(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	sink := logWriterFunc(func(p []byte) (int, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return len(p), nil
	})
	r := &fakeRepo{fetch: func(context.Context) (string, error) { return "", errors.New("offline") }}
	s, err := New(r, time.Hour, time.Second, slog.New(slog.NewJSONHandler(sink, nil)), prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	running(t, s)
	defer close(release)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("no failure event")
	}
	done := make(chan struct{})
	go func() { s.Status(); s.Trigger(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("log sink blocked Status/Trigger")
	}
}

type logWriterFunc func([]byte) (int, error)

func (f logWriterFunc) Write(p []byte) (int, error) { return f(p) }

var _ io.Writer = logWriterFunc(nil)
