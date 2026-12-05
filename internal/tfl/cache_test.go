package tfl

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Each endpoint class expires on its own TTL: a second Get inside the
// window is a cache hit, and the first Get past the window calls upstream
// again. Durations are written out per class so the test cannot pass
// alongside a wrong policy.
func TestEndpointTTLsExpirePerClass(t *testing.T) {
	cases := []struct {
		name string
		path string
		ttl  time.Duration
	}{
		{"journey", "/Journey/JourneyResults/1000013/to/1000026", 2 * time.Minute},
		{"status", "/Line/victoria/Status", 60 * time.Second},
		{"disruption", "/Line/victoria/Disruption", 45 * time.Second},
		{"arrivals", "/StopPoint/940GZZLUKSX/Arrivals", 30 * time.Second},
		{"lifts", "/Disruptions/Lifts/v2", 60 * time.Second},
		{"road", "/Road/A3/Disruption", 3 * time.Minute},
		{"crowding live", "/Crowding/940GZZLUKSX/Live", 5 * time.Minute},
		{"reference", "/StopPoint/940GZZLUKSX", 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					_, _ = w.Write([]byte(`{"v":"v1"}`))
				} else {
					_, _ = w.Write([]byte(`{"v":"v2"}`))
				}
			}))
			t.Cleanup(srv.Close)

			clock := &fakeClock{now: time.Now()}
			c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

			if _, err := c.Get(t.Context(), tc.path); err != nil {
				t.Fatalf("priming Get: %v", err)
			}
			second, err := c.Get(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("second Get: %v", err)
			}
			if string(second.Body) != `{"v":"v1"}` {
				t.Fatalf("fresh Get returned %q, want the cached v1 body", second.Body)
			}

			clock.Advance(tc.ttl - time.Second)
			third, err := c.Get(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("Get at ttl-1s: %v", err)
			}
			if string(third.Body) != `{"v":"v1"}` || calls.Load() != 1 {
				t.Fatalf("Get at ttl-1s = %q with %d upstream calls, want cached v1 with 1", third.Body, calls.Load())
			}

			clock.Advance(2 * time.Second)
			fourth, err := c.Get(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("Get at ttl+1s: %v", err)
			}
			if string(fourth.Body) != `{"v":"v2"}` || calls.Load() != 2 {
				t.Fatalf("Get at ttl+1s = %q with %d upstream calls, want refetched v2 with 2", fourth.Body, calls.Load())
			}
		})
	}
}

func TestCacheServesFreshThenRefetchesAfterTTL(t *testing.T) {
	const path = "/Journey/JourneyResults/1000013/to/1000026"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			_, _ = w.Write([]byte(`{" journeys":"v1"}`))
		} else {
			_, _ = w.Write([]byte(`{"journeys":"v2"}`))
		}
	}))
	t.Cleanup(srv.Close)

	start := time.Now()
	clock := &fakeClock{now: start}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	first, err := c.Get(t.Context(), path)
	if err != nil {
		t.Fatalf("first Get: %v", err)
	}
	if first.Stale {
		t.Errorf("fresh Get is marked stale")
	}
	if !first.RetrievedAt.Equal(start) {
		t.Errorf("fresh RetrievedAt = %v, want %v", first.RetrievedAt, start)
	}
	second, err := c.Get(t.Context(), path)
	if err != nil {
		t.Fatalf("second Get: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("fresh Get made %d upstream calls, want 1", calls.Load())
	}
	if string(first.Body) != string(second.Body) {
		t.Fatalf("fresh Get returned different bodies: %q vs %q", first.Body, second.Body)
	}
	if !second.RetrievedAt.Equal(first.RetrievedAt) || second.Stale {
		t.Errorf("cache hit = {RetrievedAt %v, Stale %v}, want the original retrieval time and Stale=false",
			second.RetrievedAt, second.Stale)
	}

	clock.Advance(2*time.Minute + time.Second)
	third, err := c.Get(t.Context(), path)
	if err != nil {
		t.Fatalf("Get after TTL: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("Get after TTL made %d upstream calls, want 2", calls.Load())
	}
	if string(third.Body) == string(first.Body) {
		t.Fatalf("Get after TTL returned the stale body %q", third.Body)
	}
}

func TestCacheMergesConcurrentMisses(t *testing.T) {
	const path = "/Line/victoria/Status"
	var calls atomic.Int32
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		once.Do(func() { close(entered) })
		<-release
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)

	c := New("test-key", WithBaseURL(srv.URL))

	const callers = 20
	bodies := make([]string, callers)
	var wg sync.WaitGroup
	wg.Go(func() {
		body, err := c.Get(t.Context(), path)
		if err != nil {
			t.Errorf("first concurrent Get: %v", err)
			return
		}
		bodies[0] = string(body.Body)
	})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatalf("upstream request never started")
	}
	for i := 1; i < callers; i++ {
		wg.Go(func() {
			body, err := c.Get(t.Context(), path)
			if err != nil {
				t.Errorf("concurrent Get: %v", err)
				return
			}
			bodies[i] = string(body.Body)
		})
	}
	close(release)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("20 concurrent Gets made %d upstream calls, want 1", calls.Load())
	}
	for i := range callers {
		if bodies[i] != `{"status":"ok"}` {
			t.Fatalf("caller %d got %q, want the shared body", i, bodies[i])
		}
	}
}

// A caller that misses the cache just before the leader's flight stores its
// result, but reaches group.Do only after that flight ends, must see the
// stored entry instead of starting a second upstream call. The hook pauses
// the late caller between its outer miss and group.Do while the leader runs
// to completion, so the interleaving is deterministic and needs no load.
func TestCacheLateMissAfterFlightSeesStoredEntry(t *testing.T) {
	const path = "/Line/victoria/Status"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)

	start := time.Now()
	clock := &fakeClock{now: start}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	missed := make(chan struct{})
	resume := make(chan struct{})
	c.afterMiss = func() {
		close(missed)
		<-resume
	}

	type outcome struct {
		resp Response
		err  error
	}
	lateDone := make(chan outcome, 1)
	go func() {
		resp, err := c.Get(t.Context(), path)
		lateDone <- outcome{resp, err}
	}()

	select {
	case <-missed:
	case <-time.After(5 * time.Second):
		t.Fatalf("late caller never reached group.Do")
	}
	// Only the late caller pauses: the leader runs without the hook.
	c.afterMiss = nil

	leader, err := c.Get(t.Context(), path)
	if err != nil {
		t.Fatalf("leader Get: %v", err)
	}
	// Move past the store so a second fetch would carry a visibly
	// different RetrievedAt from the cached one.
	clock.Advance(time.Second)
	close(resume)

	late := <-lateDone
	if late.err != nil {
		t.Fatalf("late caller Get: %v", late.err)
	}
	if calls.Load() != 1 {
		t.Fatalf("late miss after the flight stored made %d upstream calls, want 1", calls.Load())
	}
	if string(late.resp.Body) != `{"status":"ok"}` {
		t.Fatalf("late caller got %q, want the shared body", late.resp.Body)
	}
	if !late.resp.RetrievedAt.Equal(leader.RetrievedAt) {
		t.Fatalf("late caller RetrievedAt = %v, want the cached %v", late.resp.RetrievedAt, leader.RetrievedAt)
	}
}

func TestCacheServesStaleOnUpstreamError(t *testing.T) {
	const path = "/Line/victoria/Status"
	var calls atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			http.Error(w, "backend exploded", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"status":"good"}`))
	}))
	t.Cleanup(srv.Close)

	start := time.Now()
	clock := &fakeClock{now: start}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	if _, err := c.Get(t.Context(), path); err != nil {
		t.Fatalf("priming Get: %v", err)
	}
	clock.Advance(60*time.Second + time.Second)
	fail.Store(true)

	resp, err := c.Get(t.Context(), path)
	if err != nil {
		t.Fatalf("Get on upstream error: %v (want stale body, nil error)", err)
	}
	if string(resp.Body) != `{"status":"good"}` {
		t.Fatalf("Get on upstream error = %q, want the stale body", resp.Body)
	}
	if !resp.Stale {
		t.Errorf("stale fallback is not marked Stale")
	}
	if !resp.RetrievedAt.Equal(start) {
		t.Errorf("stale RetrievedAt = %v, want the original retrieval time %v", resp.RetrievedAt, start)
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (prime + failed revalidate)", calls.Load())
	}
}

// Entries are dropped past the bounded stale window: after the TTL plus the
// 10m max-stale age an upstream error returns an error, not the old body,
// and the entry is gone so the next call retries upstream.
func TestCacheDropsStalePastMaxAge(t *testing.T) {
	const path = "/Line/victoria/Status"
	var calls atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			http.Error(w, "backend exploded", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"status":"good"}`))
	}))
	t.Cleanup(srv.Close)

	clock := &fakeClock{now: time.Now()}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	if _, err := c.Get(t.Context(), path); err != nil {
		t.Fatalf("priming Get: %v", err)
	}
	// Status TTL is 60s; the max-stale window adds 10m.
	clock.Advance(60*time.Second + 10*time.Minute + time.Second)
	fail.Store(true)

	if resp, err := c.Get(t.Context(), path); err == nil {
		t.Fatalf("Get past max-stale age = %q, want an error, not the stale body", resp.Body)
	}
	if resp, err := c.Get(t.Context(), path); err == nil {
		t.Fatalf("second Get past max-stale age = %q, want an error (entry must be gone)", resp.Body)
	}
	if calls.Load() != 3 {
		t.Fatalf("upstream calls = %d, want 3 (prime + 2 failed revalidates, no stale reuse)", calls.Load())
	}
}

// An empty 200 body is a valid empty answer, not an error and not a stale
// fallback.
func TestGetReturnsEmptyBodyWithoutError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c := New("test-key", WithBaseURL(srv.URL))
	resp, err := c.Get(t.Context(), "/Line/victoria/Status")
	if err != nil {
		t.Fatalf("Get on empty 200: %v", err)
	}
	if len(resp.Body) != 0 {
		t.Fatalf("Get on empty 200 = %q, want an empty body", resp.Body)
	}
	if resp.Stale {
		t.Errorf("empty 200 body is marked Stale")
	}
}

func TestCacheRevalidatesReferenceWithETag(t *testing.T) {
	const path = "/StopPoint/940GZZLUKSX"
	const etag = `"v123"`
	var calls atomic.Int32
	var gotIfNoneMatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("If-None-Match") == etag {
			gotIfNoneMatch = etag
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = w.Write([]byte(`{"id":"940GZZLUKSX"}`))
	}))
	t.Cleanup(srv.Close)

	clock := &fakeClock{now: time.Now()}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	if _, err := c.Get(t.Context(), path); err != nil {
		t.Fatalf("priming Get: %v", err)
	}
	clock.Advance(24*time.Hour + time.Second)

	resp, err := c.Get(t.Context(), path)
	if err != nil {
		t.Fatalf("Get after reference TTL: %v", err)
	}
	if gotIfNoneMatch != etag {
		t.Fatalf("revalidation sent If-None-Match = %q, want %q", gotIfNoneMatch, etag)
	}
	if string(resp.Body) != `{"id":"940GZZLUKSX"}` {
		t.Fatalf("Get after 304 = %q, want the cached body", resp.Body)
	}
	if resp.Stale {
		t.Errorf("revalidated body is marked Stale")
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2", calls.Load())
	}
}

// The cache never holds more than maxCacheEntries entries: past the cap the
// oldest entry is evicted, so a bounded set of distinct journey paths
// cannot grow memory without bound.
func TestCacheCapsEntryCount(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	clock := &fakeClock{now: time.Now()}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock), WithRateLimit(maxCacheEntries*100))

	total := maxCacheEntries + 10
	for i := range total {
		if _, err := c.Get(t.Context(), fmt.Sprintf("/entry/%04d", i)); err != nil {
			t.Fatalf("fill call %d: %v", i, err)
		}
	}
	if n := len(c.cache.items); n > maxCacheEntries {
		t.Fatalf("cache holds %d entries, want at most %d", n, maxCacheEntries)
	}
	if _, err := c.Get(t.Context(), "/entry/0000"); err != nil {
		t.Fatalf("Get on evicted entry: %v", err)
	}
	if calls.Load() != int32(total+1) {
		t.Fatalf("upstream calls = %d, want %d (fill + one refetch of the evicted oldest)", calls.Load(), total+1)
	}
	before := calls.Load()
	if _, err := c.Get(t.Context(), fmt.Sprintf("/entry/%04d", total-1)); err != nil {
		t.Fatalf("Get on retained entry: %v", err)
	}
	if calls.Load() != before {
		t.Fatalf("retained entry called upstream: calls went %d -> %d", before, calls.Load())
	}
}

// Sweep proof: an entry past TTL+maxStaleAge is dropped even when only an
// unrelated path is fetched, so journey paths carrying places cannot linger
// in memory on a quiet server.
func TestCacheSweepsExpiredEntriesOnUnrelatedFetch(t *testing.T) {
	const pathA = "/Line/victoria/Status"
	const pathB = "/Line/central/Status"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)

	clock := &fakeClock{now: time.Now()}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	if _, err := c.Get(t.Context(), pathA); err != nil {
		t.Fatalf("priming path A: %v", err)
	}
	// Status TTL is 60s; the max-stale window adds 10m.
	clock.Advance(60*time.Second + 10*time.Minute + time.Second)

	if _, err := c.Get(t.Context(), pathB); err != nil {
		t.Fatalf("fetching path B: %v", err)
	}
	c.cache.mu.Lock()
	_, stillThere := c.cache.items[pathA]
	n := len(c.cache.items)
	c.cache.mu.Unlock()
	if stillThere {
		t.Fatalf("expired path A entry survived an unrelated fetch past the stale window")
	}
	if n != 1 {
		t.Fatalf("cache holds %d entries, want 1 (only path B)", n)
	}
}
