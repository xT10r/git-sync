package syncer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"git-sync/internal/mirror"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type fakeRepo struct {
	fetch     func(context.Context) (string, error)
	reconcile func(context.Context, string) (mirror.Result, error)
	ready     atomic.Bool
}

func (r *fakeRepo) Ready() bool            { return r.ready.Load() }
func (r *fakeRepo) Current() mirror.Result { return mirror.Result{SHA: "cached", Path: "/mirror/data"} }
func (r *fakeRepo) Fetch(ctx context.Context) (string, error) {
	if r.fetch != nil {
		return r.fetch(ctx)
	}
	return "cached", nil
}
func (r *fakeRepo) Reconcile(ctx context.Context, sha string) (mirror.Result, error) {
	if r.reconcile != nil {
		return r.reconcile(ctx, sha)
	}
	if sha == "" {
		sha = "cached"
	}
	return mirror.Result{SHA: sha, Path: "/mirror/data"}, nil
}
func newService(t *testing.T, r *fakeRepo, interval, timeout time.Duration) *Service {
	t.Helper()
	s, err := New(r, interval, timeout, slog.New(slog.NewTextHandler(io.Discard, nil)), prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func running(t *testing.T, s *Service) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Error("worker did not stop")
		}
		if s.Trigger() || !s.Status().NextAttempt.IsZero() || !s.Status().NextFetchAttempt.IsZero() {
			t.Error("stopped worker accepts triggers or retains schedule")
		}
	})
	return cancel
}
func eventually(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal("condition did not become true")
		}
		time.Sleep(time.Millisecond)
	}
}
func TestTriggerCoalesces(t *testing.T) {
	s := newService(t, &fakeRepo{}, time.Second, time.Second)
	for i := 0; i < 100; i++ {
		if !s.Trigger() {
			t.Fatal("trigger rejected")
		}
	}
	if len(s.pending) != 1 {
		t.Fatal("trigger burst not coalesced")
	}
}
func TestNetworkBackoffCannotBlockLocalRepair(t *testing.T) {
	var calls atomic.Int32
	r := &fakeRepo{fetch: func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() },
		reconcile: func(ctx context.Context, sha string) (mirror.Result, error) {
			calls.Add(1)
			return mirror.Result{SHA: "cached"}, nil
		}}
	r.ready.Store(true)
	s := newService(t, r, 15*time.Millisecond, 100*time.Millisecond)
	running(t, s)
	eventually(t, func() bool { return calls.Load() >= 3 && s.Status().Fetching })
	if !s.Status().LastSuccess.IsZero() {
		t.Fatal("cached repair advertised remote success")
	}
	eventually(t, func() bool { return s.Status().FetchError != "" })
	fetchSuccess := s.Status().LastFetchSuccess
	before := s.Status().LastLocalSuccess
	eventually(t, func() bool { return s.Status().LastLocalSuccess.After(before) })
	if status := s.Status(); !status.Degraded || !status.Ready || status.FetchError == "" || status.LastFetchSuccess != fetchSuccess || !status.LastSuccess.IsZero() {
		t.Fatalf("outage hidden: %+v", status)
	}
}
func TestWebhookCannotShortenBackoff(t *testing.T) {
	var fetchCalls atomic.Int32
	r := &fakeRepo{fetch: func(ctx context.Context) (string, error) {
		fetchCalls.Add(1)
		return "", errors.New("secret transport URL")
	}}
	s := newService(t, r, 150*time.Millisecond, time.Second)
	running(t, s)
	eventually(t, func() bool { return !s.Status().NextFetchAttempt.IsZero() && s.Status().FetchError != "" })
	deadline := s.Status().NextFetchAttempt
	// Exercise requests throughout the deadline, not just one coalesced burst.
	for time.Now().Before(deadline.Add(-10 * time.Millisecond)) {
		s.Trigger()
		if fetchCalls.Load() != 1 {
			t.Fatal("webhook bypassed failed fetch deadline")
		}
		time.Sleep(time.Millisecond)
	}
	eventually(t, func() bool { return fetchCalls.Load() >= 2 })
	eventually(t, func() bool { return s.Status().NextFetchAttempt.After(deadline) })
	next := s.Status().NextFetchAttempt
	if delay := next.Sub(s.Status().LastFetchAttempt); delay < 240*time.Millisecond {
		t.Fatalf("backoff did not grow: %s", delay)
	}
	if strings.Contains(s.Status().LastError, "secret") {
		t.Fatal("raw error exposed")
	}
}
func TestDesiredRevisionAndIndependentSuccessTimes(t *testing.T) {
	var offline atomic.Bool
	var target atomic.Value
	target.Store("first")
	r := &fakeRepo{fetch: func(ctx context.Context) (string, error) {
		if offline.Load() {
			return "", errors.New("offline")
		}
		return target.Load().(string), nil
	}}
	r.ready.Store(true)
	s := newService(t, r, 15*time.Millisecond, time.Second)
	running(t, s)
	eventually(t, func() bool { return s.Status().SHA == "first" && !s.Status().LastSuccess.IsZero() })
	target.Store("second")
	eventually(t, func() bool { return s.Status().SHA == "second" && s.Status().DesiredSHA == "second" })
	offline.Store(true)
	eventually(t, func() bool { return s.Status().FetchError != "" })
	success := s.Status().LastSuccess
	local := s.Status().LastLocalSuccess
	eventually(t, func() bool { return s.Status().LastLocalSuccess.After(local) })
	if s.Status().LastSuccess != success || !s.Status().Degraded {
		t.Fatal("cached success concealed network outage")
	}
	offline.Store(false)
	eventually(t, func() bool { return !s.Status().Degraded && s.Status().LastSuccess.After(success) })
	if testutil.ToFloat64(s.fetchAttempts.WithLabelValues("error")) == 0 || testutil.ToFloat64(s.attempts.WithLabelValues("unchanged")) == 0 {
		t.Fatal("separate metrics absent")
	}
}
func TestTimeoutResponsiveStatusAndCancellation(t *testing.T) {
	fetchStarted, localStarted := make(chan struct{}, 1), make(chan struct{}, 1)
	var activeFetch, activeLocal atomic.Int32
	r := &fakeRepo{
		fetch: func(ctx context.Context) (string, error) {
			activeFetch.Add(1)
			defer activeFetch.Add(-1)
			fetchStarted <- struct{}{}
			<-ctx.Done()
			return "", ctx.Err()
		},
		reconcile: func(ctx context.Context, sha string) (mirror.Result, error) {
			activeLocal.Add(1)
			defer activeLocal.Add(-1)
			localStarted <- struct{}{}
			<-ctx.Done()
			return mirror.Result{}, ctx.Err()
		},
	}
	s := newService(t, r, time.Hour, 70*time.Millisecond)
	cancel := running(t, s)
	for _, ch := range []chan struct{}{fetchStarted, localStarted} {
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatal("operation not started")
		}
	}
	status := s.Status()
	if !status.Fetching || !status.Syncing {
		t.Fatalf("independent operations not active: %+v", status)
	}
	for i := 0; i < 100; i++ {
		s.Trigger()
		s.Status()
	}
	eventually(t, func() bool {
		return s.Status().LocalError == "directory synchronization timed out" && s.Status().FetchError == "repository fetch timed out"
	})
	cancel()
	eventually(t, func() bool { return activeLocal.Load() == 0 && activeFetch.Load() == 0 })
	if err := s.Run(context.Background()); err == nil {
		t.Fatal("second Run accepted")
	}
}
func TestInitialNoCacheDoesNotCountAsSuccess(t *testing.T) {
	release := make(chan struct{})
	r := &fakeRepo{fetch: func(ctx context.Context) (string, error) {
		select {
		case <-release:
			return "new", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	},
		reconcile: func(ctx context.Context, sha string) (mirror.Result, error) {
			if sha == "" {
				return mirror.Result{}, mirror.ErrNoCachedRevision
			}
			return mirror.Result{SHA: sha}, nil
		}}
	s := newService(t, r, time.Hour, time.Second)
	running(t, s)
	eventually(t, func() bool { return s.Status().Fetching && !s.Status().Syncing && !s.Status().LastAttempt.IsZero() })
	if st := s.Status(); st.Degraded || !st.LastSuccess.IsZero() || !st.LastLocalSuccess.IsZero() {
		t.Fatalf("expected wait for cache: %+v", st)
	}
	if testutil.ToFloat64(s.attempts.WithLabelValues("error")) != 0 {
		t.Fatal("missing initial cache counted as failure")
	}
	close(release)
	eventually(t, func() bool { return s.Status().SHA == "new" && !s.Status().LastSuccess.IsZero() })
}
func TestStartupJournalCannotRevertNewTarget(t *testing.T) {
	var count atomic.Int32
	r := &fakeRepo{fetch: func(ctx context.Context) (string, error) { return "newest", nil },
		reconcile: func(ctx context.Context, sha string) (mirror.Result, error) {
			if count.Add(1) == 1 {
				return mirror.Result{SHA: "journal-target"}, nil
			}
			if sha != "newest" {
				return mirror.Result{}, errors.New("scheduler reverted journal to old state")
			}
			return mirror.Result{SHA: sha}, nil
		}}
	s := newService(t, r, 10*time.Millisecond, time.Second)
	running(t, s)
	eventually(t, func() bool { return s.Status().SHA == "newest" })
	if s.Status().LocalError != "" {
		t.Fatal(s.Status())
	}
}
func TestOperationsNeverOverlapWithinPhase(t *testing.T) {
	var fetch, local atomic.Int32
	var overlap atomic.Bool
	r := &fakeRepo{fetch: func(ctx context.Context) (string, error) {
		if fetch.Add(1) != 1 {
			overlap.Store(true)
		}
		defer fetch.Add(-1)
		select {
		case <-time.After(3 * time.Millisecond):
		case <-ctx.Done():
		}
		return "new", nil
	}, reconcile: func(ctx context.Context, sha string) (mirror.Result, error) {
		if local.Add(1) != 1 {
			overlap.Store(true)
		}
		defer local.Add(-1)
		select {
		case <-time.After(3 * time.Millisecond):
		case <-ctx.Done():
		}
		return mirror.Result{SHA: "new"}, nil
	}}
	s := newService(t, r, 5*time.Millisecond, time.Second)
	running(t, s)
	end := time.Now().Add(80 * time.Millisecond)
	for time.Now().Before(end) {
		s.Trigger()
		time.Sleep(time.Millisecond)
	}
	if overlap.Load() {
		t.Fatal("same-phase operations overlapped")
	}
}
func TestSafeErrorRejectsArbitraryOperationLabel(t *testing.T) {
	err := &mirror.OperationError{Operation: "token-secret", Cause: errors.New("credential")}
	if got := safeError(err, "sync"); got != "sync failed" {
		t.Fatal(got)
	}
}
func TestHealthyWebhookStormHasCooldown(t *testing.T) {
	var fetches, locals atomic.Int32
	r := &fakeRepo{
		fetch: func(ctx context.Context) (string, error) { fetches.Add(1); return "cached", nil },
		reconcile: func(ctx context.Context, sha string) (mirror.Result, error) {
			locals.Add(1)
			return mirror.Result{SHA: "cached"}, nil
		},
	}
	s := newService(t, r, time.Hour, time.Second)
	running(t, s)
	eventually(t, func() bool { return !s.Status().LastSuccess.IsZero() })
	// One phase may already be eligible when the other confirms success.
	// Even then a storm may cause at most one additional run per phase here.
	baselineFetch, baselineLocal := fetches.Load(), locals.Load()
	until := time.Now().Add(120 * time.Millisecond)
	for time.Now().Before(until) {
		s.Trigger()
		time.Sleep(time.Millisecond)
	}
	if fetches.Load() > baselineFetch+1 || locals.Load() > baselineLocal+1 {
		t.Fatal("healthy webhook storm bypassed cooldown")
	}
}
func TestWebhookCannotShortenFailedLocalRetry(t *testing.T) {
	var locals atomic.Int32
	r := &fakeRepo{reconcile: func(ctx context.Context, sha string) (mirror.Result, error) {
		locals.Add(1)
		return mirror.Result{}, errors.New("disk unavailable")
	}}
	s := newService(t, r, 150*time.Millisecond, time.Second)
	running(t, s)
	eventually(t, func() bool { return s.Status().LocalError != "" && !s.Status().NextAttempt.IsZero() })
	// The initial fetch can legitimately wake a failed initial pass with a new target.
	eventually(t, func() bool { return s.Status().DesiredSHA == "cached" && !s.Status().Fetching })
	eventually(t, func() bool { return !s.Status().NextAttempt.IsZero() })
	baseline := locals.Load()
	until := time.Now().Add(50 * time.Millisecond)
	for time.Now().Before(until) {
		s.Trigger()
		time.Sleep(time.Millisecond)
	}
	if locals.Load() != baseline {
		t.Fatal("webhook bypassed failed local retry deadline")
	}
}
