package tfl

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// endpoint is the metrics class and cache TTL for one backend path.
type endpoint struct {
	class string
	ttl   time.Duration
}

// classify maps a backend path to its endpoint class and TTL.
func classify(path string) endpoint {
	switch {
	case strings.HasPrefix(path, "/Journey"):
		return endpoint{"journey", 2 * time.Minute}
	case strings.HasPrefix(path, "/Road"):
		return endpoint{"road", 3 * time.Minute}
	case strings.HasPrefix(path, "/Disruptions/Lifts"):
		return endpoint{"lifts", time.Minute}
	case strings.HasPrefix(path, "/Crowding") && strings.Contains(path, "/Live"):
		return endpoint{"crowding", 5 * time.Minute}
	case strings.HasPrefix(path, "/BikePoint"):
		return endpoint{"bikes", time.Minute}
	case strings.Contains(path, "/Arrivals"):
		return endpoint{"arrivals", 30 * time.Second}
	case strings.Contains(path, "/Status"):
		return endpoint{"status", time.Minute}
	case strings.Contains(path, "/Disruption"):
		return endpoint{"disruption", 45 * time.Second}
	case strings.HasPrefix(path, "/StopPoint"),
		strings.HasPrefix(path, "/Mode"),
		strings.HasPrefix(path, "/Occupancy"),
		strings.HasPrefix(path, "/Place"),
		strings.HasPrefix(path, "/AirQuality"),
		strings.HasPrefix(path, "/stationdata"):
		return endpoint{"reference", 24 * time.Hour}
	default:
		return endpoint{"other", time.Minute}
	}
}

// maxStaleAge bounds how long an expired entry stays usable for
// stale-while-error. Past TTL+maxStaleAge the entry is dropped, so the cache
// cannot grow without bound on journey paths that carry origins,
// destinations and coordinates.
const maxStaleAge = 10 * time.Minute

// maxCacheEntries caps the entry count; the oldest entry is evicted past it.
const maxCacheEntries = 1000

// entry is one cached response.
type entry struct {
	body     []byte
	etag     string
	storedAt time.Time
	ttl      time.Duration
}

func (e entry) fresh(now time.Time) bool {
	return now.Before(e.storedAt.Add(e.ttl))
}

// usable reports whether an expired entry may still back a stale response.
func (e entry) usable(now time.Time) bool {
	return now.Before(e.storedAt.Add(e.ttl).Add(maxStaleAge))
}

// cache is an in-memory TTL store with singleflight to merge identical
// concurrent misses into one upstream call.
type cache struct {
	mu    sync.Mutex
	items map[string]entry
	group singleflight.Group
}

func newCache() *cache {
	return &cache{items: make(map[string]entry)}
}

// sweepLocked drops every entry past TTL+maxStaleAge. Journey paths carry
// origins, destinations and coordinates, so expired entries must not linger
// until their own key is re-requested: each cache interaction sweeps the
// whole map.
func (m *cache) sweepLocked(now time.Time) {
	for k, e := range m.items {
		if !e.usable(now) {
			delete(m.items, k)
		}
	}
}

func (m *cache) lookup(key string, now time.Time) (entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked(now)
	e, ok := m.items[key]
	if !ok || !e.fresh(now) {
		return entry{}, false
	}
	return e, true
}

func (m *cache) lookupStale(key string, now time.Time) (entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked(now)
	e, ok := m.items[key]
	if !ok || !e.usable(now) {
		delete(m.items, key)
		return entry{}, false
	}
	return e, true
}

func (m *cache) store(key string, e entry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked(e.storedAt)
	if _, ok := m.items[key]; !ok && len(m.items) >= maxCacheEntries {
		oldest := ""
		for k, v := range m.items {
			if oldest == "" || v.storedAt.Before(m.items[oldest].storedAt) ||
				(v.storedAt.Equal(m.items[oldest].storedAt) && k < oldest) {
				oldest = k
			}
		}
		delete(m.items, oldest)
	}
	m.items[key] = e
}

// maxThrottleRetries bounds how many times a throttled request is retried.
const maxThrottleRetries = 3

// throttleBackoff returns the wait before retry attempt: 1s, 2s, 4s,
// capped at 30s.
func throttleBackoff(attempt int) time.Duration {
	return min(time.Second<<attempt, 30*time.Second)
}

// parseRetryAfter reads a Retry-After header: delta seconds or an HTTP date,
// capped at 30s. Unknown shapes mean no extra hold beyond the back-off.
func parseRetryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	if secs, err := strconv.Atoi(header); err == nil {
		return min(max(time.Duration(secs)*time.Second, 0), 30*time.Second)
	}
	if at, err := http.ParseTime(header); err == nil {
		return min(max(at.Sub(now), 0), 30*time.Second)
	}
	return 0
}

// StatusError is a backend answer whose status still carries a usable body:
// the journey planner's 300 disambiguation. It travels as an error because
// only 200 produces a Response; the body is already scrubbed.
type StatusError struct {
	Path   string
	Status int
	Body   []byte
}

// Error describes the failed request without leaking the body.
func (e *StatusError) Error() string {
	return fmt.Sprintf("tfl: GET %s: backend status %d with disambiguation body", e.Path, e.Status)
}

// upstreamResult is one attempt's outcome.
type upstreamResult struct {
	body []byte
	// stale reports a stale-cache fallback served after an error.
	stale bool
	// retryAfter is the backend's Retry-After hold, zero when absent.
	retryAfter time.Duration
	// throttled asks fetch to back off and retry.
	throttled bool
	// retrievedAt is when the body was retrieved upstream.
	retrievedAt time.Time
}

// fetch performs one upstream GET for path: header-only key, a limiter slot
// per attempt, scrubbed body, ETag revalidation of expired reference
// entries, back-off on throttling, and stale-while-error inside the bounded
// stale window. Upstream work runs on work so one caller's cancellation
// cannot fail the others; waits stay on wait so a cancelled caller still
// stops waiting.
func (c *Client) fetch(work, wait context.Context, path string) (Response, error) {
	class := classify(path)
	caller := CallerFrom(work)
	stale, hasStale := c.cache.lookupStale(path, c.clock.Now())

	for attempt := 0; ; attempt++ {
		// Asked before the limiter, so a refused caller takes no slot.
		if c.gate != nil {
			if err := c.gate(work, caller); err != nil {
				c.stats.addRefusal()
				return Response{}, &refusal{caller: caller, err: err}
			}
		}
		if err := c.limiter.wait(wait); err != nil {
			return Response{}, err
		}
		res, err := c.attempt(work, path, class, caller, stale, hasStale)
		if err != nil {
			return Response{}, err
		}
		if !res.throttled {
			return Response{Body: res.body, RetrievedAt: res.retrievedAt, Stale: res.stale}, nil
		}
		hold := max(throttleBackoff(attempt), res.retryAfter)
		c.limiter.noteThrottle(hold)
		if attempt >= maxThrottleRetries {
			if hasStale {
				return Response{Body: bytes.Clone(stale.body), RetrievedAt: stale.storedAt, Stale: true}, nil
			}
			return Response{}, fmt.Errorf("tfl: GET %s: backend throttled the request: %w", path, ErrUnavailable)
		}
		select {
		case <-wait.Done():
			return Response{}, wait.Err()
		case <-c.clock.After(hold):
		}
	}
}

// attempt makes one upstream request. It returns the body on success, a
// stale fallback on errors when one is usable, or throttled=true when the
// backend asked for back-off.
func (c *Client) attempt(work context.Context, path string, class endpoint, caller string, stale entry, hasStale bool) (upstreamResult, error) {
	now := c.clock.Now()
	c.stats.addCall(class.class, caller)

	req, err := http.NewRequestWithContext(work, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return upstreamResult{}, err
	}
	// The key travels only as the app_key header, never in the URL.
	req.Header.Set("app_key", c.apiKey)
	// The backend answers 403 to Go's default user agent.
	req.Header.Set("User-Agent", UserAgent)
	if hasStale && stale.etag != "" {
		req.Header.Set("If-None-Match", stale.etag)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if hasStale {
			return upstreamResult{body: bytes.Clone(stale.body), stale: true, retrievedAt: stale.storedAt}, nil
		}
		return upstreamResult{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusNotModified && hasStale:
		c.cache.store(path, entry{body: stale.body, etag: stale.etag, storedAt: now, ttl: class.ttl})
		return upstreamResult{body: bytes.Clone(stale.body), retrievedAt: now}, nil
	case resp.StatusCode == http.StatusOK:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			if hasStale {
				return upstreamResult{body: bytes.Clone(stale.body), stale: true, retrievedAt: stale.storedAt}, nil
			}
			return upstreamResult{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		body = c.scrub(body)
		c.cache.store(path, entry{body: body, etag: resp.Header.Get("ETag"), storedAt: now, ttl: class.ttl})
		return upstreamResult{body: bytes.Clone(body), retrievedAt: now}, nil
	case resp.StatusCode == http.StatusMultipleChoices:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return upstreamResult{}, err
		}
		body = c.scrub(body)
		return upstreamResult{}, &StatusError{Path: path, Status: resp.StatusCode, Body: body}
	case resp.StatusCode == 420 || resp.StatusCode == http.StatusTooManyRequests:
		c.stats.addThrottle()
		return upstreamResult{throttled: true, retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), now)}, nil
	case resp.StatusCode >= 500:
		if hasStale {
			return upstreamResult{body: bytes.Clone(stale.body), stale: true, retrievedAt: stale.storedAt}, nil
		}
		return upstreamResult{}, fmt.Errorf("tfl: GET %s: backend status %d: %w", path, resp.StatusCode, ErrUnavailable)
	default:
		return upstreamResult{}, fmt.Errorf("tfl: GET %s: backend status %d", path, resp.StatusCode)
	}
}

// scrub removes any app_key value from body: the client's own key is
// replaced directly, which closes every echo shape, and the pattern pass
// catches values the client did not send.
func (c *Client) scrub(body []byte) []byte {
	if c.apiKey != "" {
		body = bytes.ReplaceAll(body, []byte(c.apiKey), []byte("REDACTED"))
	}
	return ScrubAppKey(body)
}
