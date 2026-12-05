package tfl

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 420 and 429 both mean throttling: the client backs off and retries instead
// of failing the call.
func TestThrottledResponsesBackOffAndRetry(t *testing.T) {
	cases := []struct {
		name   string
		status int
	}{
		{"too many requests", http.StatusTooManyRequests},
		{"enhance your calm", 420},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) <= 2 {
					w.WriteHeader(tc.status)
					return
				}
				_, _ = w.Write([]byte(`{"status":"recovered"}`))
			}))
			t.Cleanup(srv.Close)

			start := time.Now()
			clock := &fakeClock{now: start}
			c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

			resp, err := c.Get(t.Context(), "/Line/victoria/Status")
			if err != nil {
				t.Fatalf("Get after throttling: %v", err)
			}
			if string(resp.Body) != `{"status":"recovered"}` {
				t.Fatalf("Get after throttling = %q, want the recovered body", resp.Body)
			}
			if resp.Stale {
				t.Errorf("recovered body is marked Stale")
			}
			if calls.Load() != 3 {
				t.Fatalf("upstream calls = %d, want 3 (2 throttled + 1 success)", calls.Load())
			}
			if clock.Now().Equal(start) {
				t.Errorf("client did not back off: clock never advanced")
			}
			if m := c.Metrics(); m.Throttles != 2 {
				t.Errorf("throttles = %d, want 2", m.Throttles)
			}
		})
	}
}

// The retry waits out Retry-After when the backend names a longer hold than
// the back-off.
func TestThrottledRetryHonoursRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"status":"recovered"}`))
	}))
	t.Cleanup(srv.Close)

	start := time.Now()
	clock := &fakeClock{now: start}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	resp, err := c.Get(t.Context(), "/Line/victoria/Status")
	if err != nil {
		t.Fatalf("Get after throttling: %v", err)
	}
	if string(resp.Body) != `{"status":"recovered"}` {
		t.Fatalf("Get after throttling = %q, want the recovered body", resp.Body)
	}
	if elapsed := clock.Now().Sub(start); elapsed < 5*time.Second {
		t.Errorf("retry ignored Retry-After: clock advanced %v, want >= 5s", elapsed)
	}
}

// A throttling response holds back other paths too: the limiter records the
// back-off globally instead of letting every path retry at once.
func TestThrottleHoldsBackOtherPaths(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/Line/slow/Status") {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)

	clock := &fakeClock{now: time.Now()}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	if _, err := c.Get(t.Context(), "/Line/slow/Status"); err == nil {
		t.Fatalf("Get on persistent 429 succeeded, want an error")
	}
	mark := clock.Now()
	resp, err := c.Get(t.Context(), "/Line/fast/Status")
	if err != nil {
		t.Fatalf("Get on another path after throttling: %v", err)
	}
	if string(resp.Body) != `{"status":"ok"}` {
		t.Fatalf("Get on another path = %q, want the ok body", resp.Body)
	}
	// The slow path's back-offs were 1s+2s+4s and its last attempt noted an
	// 8s hold, so the fast path must wait that hold out.
	if elapsed := clock.Now().Sub(mark); elapsed < 7*time.Second {
		t.Errorf("other path did not wait out the throttle hold: clock advanced %v, want >= 7s", elapsed)
	}
}

// Relentless throttling fails boundedly instead of retrying forever.
func TestPersistentThrottlingFailsBounded(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)

	clock := &fakeClock{now: time.Now()}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	if _, err := c.Get(t.Context(), "/Line/victoria/Status"); err == nil {
		t.Fatalf("Get on persistent 429 succeeded, want an error")
	} else if strings.Contains(err.Error(), "test-key") {
		t.Fatalf("error leaks the key: %v", err)
	}
	if calls.Load() > 10 {
		t.Fatalf("upstream calls = %d, want a small bounded number", calls.Load())
	}
	if m := c.Metrics(); m.Throttles != int(calls.Load()) {
		t.Errorf("throttles = %d, want one per upstream call (%d)", m.Throttles, calls.Load())
	}
}
