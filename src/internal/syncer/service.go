// Package syncer coordinates independent network and local reconciliation workers.
package syncer

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"git-sync/internal/mirror"
	"github.com/prometheus/client_golang/prometheus"
)

type Repository interface {
	Fetch(context.Context) (string, error)
	Reconcile(context.Context, string) (mirror.Result, error)
	Current() mirror.Result
	Ready() bool
}

type Status struct {
	SHA              string    `json:"sha"`
	Path             string    `json:"path"`
	Ready            bool      `json:"ready"`
	Degraded         bool      `json:"degraded"`
	Syncing          bool      `json:"syncing"`
	LastAttempt      time.Time `json:"last_attempt"`
	LastSuccess      time.Time `json:"last_success"`
	AppliedAt        time.Time `json:"applied_at"`
	LastError        string    `json:"last_error,omitempty"`
	NextAttempt      time.Time `json:"next_attempt"`
	DesiredSHA       string    `json:"desired_sha"`
	Fetching         bool      `json:"fetching"`
	LastFetchAttempt time.Time `json:"last_fetch_attempt"`
	LastFetchSuccess time.Time `json:"last_fetch_success"`
	NextFetchAttempt time.Time `json:"next_fetch_attempt"`
	LastLocalSuccess time.Time `json:"last_local_success"`
	FetchError       string    `json:"fetch_error,omitempty"`
	LocalError       string    `json:"local_error,omitempty"`
}

type Service struct {
	mu                                             sync.RWMutex
	repo                                           Repository
	interval, timeLimit                            time.Duration
	logger                                         *slog.Logger
	pending                                        chan struct{}
	status                                         Status
	started, stopping                              bool
	attempts, fetchAttempts                        *prometheus.CounterVec
	duration, fetchDuration                        prometheus.Histogram
	lastSuccess, lastApplied, lastFetch, lastLocal prometheus.Gauge
	ready                                          prometheus.GaugeFunc
}

func New(repo Repository, interval, timeout time.Duration, logger *slog.Logger, reg prometheus.Registerer) (*Service, error) {
	if repo == nil || logger == nil || reg == nil || interval <= 0 || timeout <= 0 {
		return nil, errors.New("invalid sync service configuration")
	}
	current := repo.Current()
	s := &Service{repo: repo, interval: interval, timeLimit: timeout, logger: logger, pending: make(chan struct{}, 1), status: Status{SHA: current.SHA, Path: current.Path, AppliedAt: current.AppliedAt}}
	s.attempts = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "git_sync_attempts_total", Help: "Completed local reconciliations by outcome."}, []string{"outcome"})
	for _, v := range []string{"applied", "unchanged", "error"} {
		s.attempts.WithLabelValues(v)
	}
	s.fetchAttempts = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "git_sync_fetch_attempts_total", Help: "Completed fetch attempts by outcome."}, []string{"outcome"})
	for _, v := range []string{"success", "error"} {
		s.fetchAttempts.WithLabelValues(v)
	}
	s.duration = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "git_sync_duration_seconds", Help: "Local reconciliation duration."})
	s.fetchDuration = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "git_sync_fetch_duration_seconds", Help: "Fetch duration."})
	s.lastSuccess = prometheus.NewGauge(prometheus.GaugeOpts{Name: "git_sync_last_success_timestamp_seconds", Help: "Last successful fetch confirmed by local reconciliation."})
	s.lastApplied = prometheus.NewGauge(prometheus.GaugeOpts{Name: "git_sync_last_application_timestamp_seconds", Help: "Last fully applied revision time."})
	s.lastFetch = prometheus.NewGauge(prometheus.GaugeOpts{Name: "git_sync_last_fetch_success_timestamp_seconds", Help: "Last successful fetch in this process."})
	s.lastLocal = prometheus.NewGauge(prometheus.GaugeOpts{Name: "git_sync_last_local_success_timestamp_seconds", Help: "Last successful local reconciliation."})
	s.ready = prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "git_sync_ready", Help: "The data directory is fully applied."}, func() float64 {
		if repo.Ready() {
			return 1
		}
		return 0
	})
	for _, c := range []prometheus.Collector{s.attempts, s.fetchAttempts, s.duration, s.fetchDuration, s.lastSuccess, s.lastApplied, s.lastFetch, s.lastLocal, s.ready} {
		if err := reg.Register(c); err != nil {
			return nil, err
		}
	}
	if current.SHA != "" {
		s.lastApplied.Set(float64(current.AppliedAt.Unix()))
	}
	return s, nil
}

func (s *Service) Status() Status {
	s.mu.RLock()
	status := s.status
	s.mu.RUnlock()
	status.Ready = s.repo.Ready()
	return status
}

// Trigger coalesces requests. The dispatcher enforces cooldown and retry deadlines.
func (s *Service) Trigger() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.stopping {
		return false
	}
	select {
	case s.pending <- struct{}{}:
	default:
	}
	return true
}

func safeError(err error, phase string) string {
	message := phase + " failed"
	var op *mirror.OperationError
	if errors.As(err, &op) {
		// Never concatenate untrusted error text, even an unexpected operation label.
		switch op.Operation {
		case "fetch", "prepare", "apply", "state", "journal", "inspect":
			message += " during " + op.Operation
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return phase + " timed out"
	}
	if errors.Is(err, context.Canceled) {
		return phase + " canceled"
	}
	return message
}

func (s *Service) updateErrors() {
	s.status.Degraded = s.status.FetchError != "" || s.status.LocalError != ""
	s.status.LastError = s.status.LocalError
	if s.status.LastError == "" {
		s.status.LastError = s.status.FetchError
	}
}
