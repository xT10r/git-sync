package syncer

import (
	"context"
	"errors"
	"sync"
	"time"

	"git-sync/internal/mirror"
)

type completion struct {
	sha        string
	result     mirror.Result
	err        error
	start, end time.Time
	generation uint64
}

func (s *Service) Run(parent context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("sync worker already started")
	}
	s.started = true
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	defer func() {
		s.mu.Lock()
		s.stopping = true
		s.mu.Unlock()
		cancel()
		workers.Wait()
		s.mu.Lock()
		s.status.Syncing, s.status.Fetching = false, false
		s.status.NextAttempt, s.status.NextFetchAttempt = time.Time{}, time.Time{}
		s.mu.Unlock()
	}()
	network, local := make(chan completion, 1), make(chan completion, 1)
	now := time.Now().UTC()
	fetchNext, localNext := now, now
	var fetchEnd, localEnd time.Time
	var fetching, applying, fetchFailed, localFailed, fetchPending, localPending bool
	var desired string
	var generation, confirmed uint64
	backoff := newRetryBackoff(s.interval)
	cooldown := min(s.interval, time.Second)
	timer := time.NewTimer(0)
	defer timer.Stop()
	advance := func(deadline, finished, now time.Time) time.Time {
		candidate := now
		if earliest := finished.Add(cooldown); earliest.After(candidate) {
			candidate = earliest
		}
		if deadline.IsZero() || candidate.Before(deadline) {
			return candidate
		}
		return deadline
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		now = time.Now().UTC()
		if !fetching && !fetchNext.IsZero() && !now.Before(fetchNext) {
			fetching, fetchPending = true, false
			fetchNext = time.Time{}
			s.mu.Lock()
			s.status.Fetching, s.status.LastFetchAttempt = true, now
			s.mu.Unlock()
			workers.Add(1)
			go func(start time.Time) {
				defer workers.Done()
				opctx, stop := context.WithTimeout(ctx, s.timeLimit)
				defer stop()
				sha, err := s.repo.Fetch(opctx)
				network <- completion{sha: sha, err: err, start: start, end: time.Now().UTC()}
			}(now)
		}
		if !applying && !localNext.IsZero() && !now.Before(localNext) {
			applying, localPending = true, false
			localNext = time.Time{}
			s.mu.Lock()
			s.status.Syncing, s.status.LastAttempt = true, now
			s.mu.Unlock()
			workers.Add(1)
			go func(start time.Time, sha string, gen uint64) {
				defer workers.Done()
				opctx, stop := context.WithTimeout(ctx, s.timeLimit)
				defer stop()
				result, err := s.repo.Reconcile(opctx, sha)
				local <- completion{result: result, err: err, start: start, end: time.Now().UTC(), generation: gen}
			}(now, desired, generation)
		}
		s.mu.Lock()
		s.status.NextAttempt, s.status.NextFetchAttempt = localNext, fetchNext
		s.status.DesiredSHA = desired
		s.mu.Unlock()
		var wake time.Time
		if !fetching {
			wake = fetchNext
		}
		if !applying && !localNext.IsZero() && (wake.IsZero() || localNext.Before(wake)) {
			wake = localNext
		}
		var tick <-chan time.Time
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		if !wake.IsZero() {
			timer.Reset(max(time.Duration(0), time.Until(wake)))
			tick = timer.C
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick:
		case <-s.pending:
			now = time.Now().UTC()
			if fetching {
				fetchPending = true
			} else if !fetchFailed {
				fetchNext = advance(fetchNext, fetchEnd, now)
			}
			if applying {
				localPending = true
			} else if !localFailed && desired != "" {
				localNext = advance(localNext, localEnd, now)
			}
		case c := <-network:
			fetching, fetchEnd, fetchFailed = false, c.end, c.err != nil
			fetchNext = c.end.Add(backoff.next(c.err == nil))
			s.fetchDuration.Observe(c.end.Sub(c.start).Seconds())
			s.mu.Lock()
			s.status.Fetching = false
			fetchRecovered := c.err == nil && s.status.FetchError != ""
			var fetchMessage string
			if c.err != nil {
				s.status.FetchError = safeError(c.err, "repository fetch")
				s.fetchAttempts.WithLabelValues("error").Inc()
				fetchMessage = s.status.FetchError
			} else {
				changed := desired != c.sha
				desired = c.sha
				generation++
				s.status.FetchError = ""
				s.status.LastFetchSuccess = c.end
				s.lastFetch.Set(float64(c.end.Unix()))
				s.fetchAttempts.WithLabelValues("success").Inc()
				if applying {
					localPending = true
				} else if changed {
					localNext = c.end
				} else if !localFailed {
					localNext = advance(localNext, localEnd, c.end)
				}
			}
			s.updateErrors()
			s.mu.Unlock()
			if fetchMessage != "" {
				s.logger.Warn(fetchMessage)
			}
			if fetchRecovered {
				s.logger.Info("repository fetch recovered")
			}
			if fetchPending && !fetchFailed {
				fetchNext = advance(fetchNext, fetchEnd, c.end)
			}
		case c := <-local:
			applying, localEnd = false, c.end
			localNext = c.end.Add(s.interval)
			s.mu.Lock()
			s.status.Syncing = false
			var localMessage, applicationMessage, reason string
			localRecovered := c.err == nil && s.status.LocalError != ""
			previousSHA := s.status.SHA
			if errors.Is(c.err, mirror.ErrNoCachedRevision) {
				// A concurrent fetch may already have supplied a first usable revision.
				if desired == "" {
					localNext = time.Time{}
				} else {
					localNext = c.end
				}
			} else {
				s.duration.Observe(c.end.Sub(c.start).Seconds())
				localFailed = c.err != nil
				if c.err != nil {
					s.status.LocalError = safeError(c.err, "directory synchronization")
					s.attempts.WithLabelValues("error").Inc()
					localMessage = s.status.LocalError
				} else {
					if desired == "" {
						desired = c.result.SHA
					}
					s.status.SHA, s.status.Path, s.status.AppliedAt = c.result.SHA, c.result.Path, c.result.AppliedAt
					s.status.LocalError = ""
					s.status.LastLocalSuccess = c.end
					s.lastLocal.Set(float64(c.end.Unix()))
					if c.result.SHA == desired && c.generation > confirmed && s.status.FetchError == "" {
						confirmed = c.generation
						s.status.LastSuccess = c.end
						s.lastSuccess.Set(float64(c.end.Unix()))
					}
					outcome := "unchanged"
					if c.result.Applied {
						outcome = "applied"
						s.lastApplied.Set(float64(c.result.AppliedAt.Unix()))
						applicationMessage, reason = "revision applied", "revision_change"
						if previousSHA == c.result.SHA {
							applicationMessage, reason = "directory repaired", "local_drift"
						}
					}
					s.attempts.WithLabelValues(outcome).Inc()
					if c.result.SHA != desired {
						localNext = c.end
					}
				}
			}
			s.updateErrors()
			s.mu.Unlock()
			if localMessage != "" {
				s.logger.Warn(localMessage)
			}
			if localRecovered {
				s.logger.Info("directory synchronization recovered")
			}
			if applicationMessage != "" {
				s.logger.Info(applicationMessage, "sha", c.result.SHA, "reason", reason)
			}
			if localPending && !localFailed && desired != "" {
				localNext = advance(localNext, localEnd, c.end)
			}
		}
	}
}
