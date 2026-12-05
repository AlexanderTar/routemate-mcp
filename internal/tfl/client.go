// Package tfl is the only path to api.tfl.gov.uk.
package tfl

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

// DefaultBaseURL is the production journey backend. The readiness probe
// reaches it directly, outside the counted client.
const DefaultBaseURL = "https://api.tfl.gov.uk"

// UserAgent names this client to the backend, with no user details. The
// readiness probe sends the same agent: the backend edge answers 403 to
// Go's default user agent, so every outbound backend request must set it.
const UserAgent = "routemate/0.1"

// Response is one backend answer: the scrubbed body, when it was retrieved
// upstream, and whether it is a stale fallback served after an upstream
// error or throttling. Tools derive retrieved_at, valid_for_minutes and
// confidence from RetrievedAt, the endpoint TTL and Stale.
type Response struct {
	Body        []byte
	RetrievedAt time.Time
	Stale       bool
}

// ErrUnavailable marks a failure to get any answer from the backend: it
// could not be reached, failed or kept throttling. Retrying later may work,
// unlike an answer that says there is no such thing.
var ErrUnavailable = errors.New("backend unavailable")

// Client fetches data from the journey planner backend.
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	clock      Clock
	cache      *cache
	limiter    *limiter
	stats      *stats
	gate       Gate
	// afterMiss pauses a caller between its outer cache miss and group.Do.
	// Tests set it to force the late-miss interleaving deterministically;
	// it is nil in production.
	afterMiss func()
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL overrides the default backend address (used by tests).
func WithBaseURL(url string) Option {
	return func(c *Client) {
		c.baseURL = strings.TrimSuffix(url, "/")
	}
}

// WithHTTPClient overrides the default HTTP client.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		c.httpClient = h
	}
}

// WithClock overrides the clock used for cache expiry (used by tests). The
// configured rate limit is preserved.
func WithClock(clock Clock) Option {
	return func(c *Client) {
		c.clock = clock
		c.limiter.clock = clock
	}
}

// WithRateLimit overrides the default 450 upstream calls a minute.
func WithRateLimit(perMinute int) Option {
	return func(c *Client) {
		if perMinute > 0 {
			c.limiter.limit = perMinute
		}
	}
}

type callerIDKey struct{}

// WithCaller tags ctx with a caller id so hosted budgets can count upstream
// calls per caller later.
func WithCaller(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callerIDKey{}, id)
}

// CallerFrom returns the caller id carried by ctx, or "anonymous".
func CallerFrom(ctx context.Context) string {
	if id, ok := ctx.Value(callerIDKey{}).(string); ok && id != "" {
		return id
	}
	return "anonymous"
}

// New returns a Client using apiKey for backend requests.
func New(apiKey string, opts ...Option) *Client {
	clock := realClock{}
	c := &Client{
		baseURL:    DefaultBaseURL,
		apiKey:     apiKey,
		httpClient: http.DefaultClient,
		clock:      clock,
		cache:      newCache(),
		limiter:    newLimiter(clock),
		stats:      newStats(),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Get fetches path from the backend and returns the scrubbed response body,
// serving fresh cache entries and merging concurrent identical misses.
// Concurrent Gets for one path share a single upstream call that runs
// detached from any one caller: cancelling one caller does not fail the
// others, and the upstream call is counted against the caller that started
// it. A caller that cancels while still waiting for a limiter slot aborts
// the shared fetch; once the upstream request is in flight, cancellation no
// longer stops it.
func (c *Client) Get(ctx context.Context, path string) (Response, error) {
	if e, ok := c.cache.lookup(path, c.clock.Now()); ok {
		c.stats.addHit()
		hit := Response{Body: bytes.Clone(e.body), RetrievedAt: e.storedAt}
		Note(ctx, path, hit)
		return hit, nil
	}
	if c.afterMiss != nil {
		c.afterMiss()
	}
	shared := context.WithoutCancel(ctx)
	for {
		res, err, _ := c.cache.group.Do(path, func() (any, error) {
			if e, ok := c.cache.lookup(path, c.clock.Now()); ok {
				c.stats.addHit()
				return Response{Body: bytes.Clone(e.body), RetrievedAt: e.storedAt}, nil
			}
			return c.fetch(shared, ctx, path)
		})
		// Another caller's refusal says nothing about this one: ask again.
		if r, ok := errors.AsType[*refusal](err); ok && r.caller != CallerFrom(ctx) {
			continue
		}
		if err != nil {
			return Response{}, err
		}
		out := res.(Response)
		out.Body = bytes.Clone(out.Body)
		Note(ctx, path, out)
		return out, nil
	}
}

// Gate decides whether caller may make one more upstream call.
type Gate func(ctx context.Context, caller string) error

// WithGate asks gate before every upstream call. Its error refuses the call
// and reaches only the caller it was about; cached answers never ask.
func WithGate(gate Gate) Option {
	return func(c *Client) {
		c.gate = gate
	}
}

// refusal is a gate's answer about one caller, kept apart from failures that
// every caller sharing an upstream call should see.
type refusal struct {
	caller string
	err    error
}

func (r *refusal) Error() string { return r.err.Error() }
func (r *refusal) Unwrap() error { return r.err }
