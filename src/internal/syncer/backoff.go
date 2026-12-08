package syncer

import (
	"math/rand/v2"
	"time"
)

// retryBackoff belongs to the worker. It never shortens the configured interval.
type retryBackoff struct {
	interval time.Duration
	ceiling  time.Duration
	current  time.Duration
}

func newRetryBackoff(interval time.Duration) retryBackoff {
	return retryBackoff{interval: interval, ceiling: max(interval, 5*time.Minute)}
}

func (b *retryBackoff) next(success bool) time.Duration {
	if success {
		b.current = 0
		return b.interval
	}
	if b.current == 0 {
		b.current = b.interval
	} else if b.current > b.ceiling/2 {
		b.current = b.ceiling
	} else {
		b.current *= 2
	}
	spread := b.current / 5
	lower := max(b.interval, b.current-spread)
	upper := b.ceiling
	if spread <= b.ceiling-b.current {
		upper = b.current + spread
	}
	// #nosec G404 -- Scheduling jitter is nonsecurity randomness, never a token or key.
	return lower + time.Duration(rand.Int64N(int64(upper-lower)+1))
}
