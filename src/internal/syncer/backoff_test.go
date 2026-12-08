package syncer

import (
	"testing"
	"time"
)

func TestRetryDelayGrowthCapAndRecovery(t *testing.T) {
	b := newRetryBackoff(30 * time.Second)
	for _, nominal := range []time.Duration{30, 60, 120, 240, 300, 300, 300} {
		nominal *= time.Second
		delay := b.next(false)
		lower := max(30*time.Second, nominal-nominal/5)
		upper := min(5*time.Minute, nominal+nominal/5)
		if delay < lower || delay > upper {
			t.Fatalf("nominal %s: retry %s outside [%s, %s]", nominal, delay, lower, upper)
		}
	}
	if delay := b.next(true); delay != 30*time.Second {
		t.Fatalf("successful reconciliation did not reset interval: %s", delay)
	}
	if delay := b.next(false); delay < 30*time.Second || delay > 36*time.Second {
		t.Fatalf("failure after recovery retained old backoff: %s", delay)
	}
}

func TestRetryDelayPreservesLongIntervalsAndDoesNotOverflow(t *testing.T) {
	for _, interval := range []time.Duration{10 * time.Minute, time.Duration(1<<63 - 1)} {
		b := newRetryBackoff(interval)
		for i := 0; i < 100; i++ {
			if delay := b.next(false); delay != interval {
				t.Fatalf("interval %s became %s", interval, delay)
			}
		}
	}
}
