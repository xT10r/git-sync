package syncer

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"git-sync/internal/mirror"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestReadinessReflectsPartialApplication(t *testing.T) {
	var failed atomic.Bool
	r := &fakeRepo{reconcile: func(ctx context.Context, sha string) (mirror.Result, error) {
		if failed.Load() {
			return mirror.Result{}, errors.New("application interrupted")
		}
		return mirror.Result{SHA: "cached"}, nil
	}}
	r.ready.Store(true)
	s := newService(t, r, 10*time.Millisecond, time.Second)
	running(t, s)
	eventually(t, func() bool { return !s.Status().LastLocalSuccess.IsZero() })
	failed.Store(true)
	r.ready.Store(false)
	if s.Status().Ready || testutil.ToFloat64(s.ready) != 0 {
		t.Fatal("partial directory advertised ready")
	}
	eventually(t, func() bool { return s.Status().LocalError != "" })
	if s.Status().SHA != "cached" {
		t.Fatal("partial apply lost last applied SHA")
	}
	failed.Store(false)
	r.ready.Store(true)
	eventually(t, func() bool { return !s.Status().Degraded })
	if !s.Status().Ready || testutil.ToFloat64(s.ready) != 1 {
		t.Fatal("readiness not restored")
	}
}
