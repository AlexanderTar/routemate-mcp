package tfl

import (
	"context"
	"sync"
	"time"
)

// defaultRateLimitPerMinute stays below the backend's published ceiling of
// 500 calls a minute per feed.
const defaultRateLimitPerMinute = 450

// limiter allows at most limit upstream calls per rolling minute window, and
// holds back every caller while a backend throttling response is fresh.
type limiter struct {
	mu          sync.Mutex
	clock       Clock
	limit       int
	windowStart time.Time
	count       int
	// throttledUntil holds back new attempts until the backend has had time
	// to recover. Set from Retry-After or the back-off on 420/429.
	throttledUntil time.Time
}

func newLimiter(clock Clock) *limiter {
	return &limiter{clock: clock, limit: defaultRateLimitPerMinute}
}

// wait blocks until one call fits in the current window and any backend
// throttling hold has expired.
func (l *limiter) wait(ctx context.Context) error {
	for {
		l.mu.Lock()
		now := l.clock.Now()
		if l.windowStart.IsZero() || now.Sub(l.windowStart) >= time.Minute {
			l.windowStart = now
			l.count = 0
		}
		var delay time.Duration
		if until := l.throttledUntil.Sub(now); until > 0 {
			delay = until
		}
		if l.count >= l.limit {
			if window := l.windowStart.Add(time.Minute).Sub(now); window > delay {
				delay = window
			}
		}
		if delay <= 0 {
			l.count++
			l.mu.Unlock()
			return nil
		}
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-l.clock.After(delay):
		}
	}
}

// noteThrottle holds back new attempts for d from now, extending any
// existing hold. Other requests hitting the limiter wait out the same hold
// instead of calling into a throttling backend.
func (l *limiter) noteThrottle(d time.Duration) {
	if d <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if until := l.clock.Now().Add(d); until.After(l.throttledUntil) {
		l.throttledUntil = until
	}
}
