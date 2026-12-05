package tfl

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The default limiter allows 450 upstream calls a minute; the 451st call
// waits for the window to roll over instead of hammering the backend.
func TestLimiterWaitsPastThePerMinuteBudget(t *testing.T) {
	var upstream int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream++
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	start := time.Now()
	clock := &fakeClock{now: start}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	for i := range 450 {
		_, err := c.Get(t.Context(), fmt.Sprintf("/Line/mode/tube/Status?n=%d", i))
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if !clock.Now().Equal(start) {
		t.Errorf("clock moved to %v with only 450 calls, want no wait before the budget is used up", clock.Now().Sub(start))
	}
	if _, err := c.Get(t.Context(), "/Line/mode/tube/Status?n=450"); err != nil {
		t.Fatalf("call 450: %v", err)
	}
	if upstream != 451 {
		t.Fatalf("upstream calls = %d, want 451", upstream)
	}
	if clock.Now().Sub(start) < time.Minute {
		t.Errorf("451st call did not wait: clock advanced only %v", clock.Now().Sub(start))
	}
}

// A throttled retry takes a limiter slot like any other upstream call: with
// 449 of the default 450/min budget used, a 429-then-success fetch waits for
// the window on its retry instead of firing straight after the back-off.
func TestThrottledRetryTakesLimiterSlot(t *testing.T) {
	var targetCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/Line/target/Status") {
			if targetCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = w.Write([]byte(`{"status":"recovered"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	start := time.Now()
	clock := &fakeClock{now: start}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	for i := range 449 {
		if _, err := c.Get(t.Context(), fmt.Sprintf("/Line/mode/tube/Status?n=%d", i)); err != nil {
			t.Fatalf("filler call %d: %v", i, err)
		}
	}

	resp, err := c.Get(t.Context(), "/Line/target/Status")
	if err != nil {
		t.Fatalf("Get after throttling: %v", err)
	}
	if string(resp.Body) != `{"status":"recovered"}` {
		t.Fatalf("Get after throttling = %q, want the recovered body", resp.Body)
	}
	if targetCalls.Load() != 2 {
		t.Fatalf("target upstream calls = %d, want 2 (throttled + success)", targetCalls.Load())
	}
	if elapsed := clock.Now().Sub(start); elapsed < 59*time.Second {
		t.Errorf("throttled retry did not take a limiter slot: clock advanced %v, want >= 59s", elapsed)
	}
}
