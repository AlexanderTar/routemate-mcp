package hosted

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Ping reports whether the store answers.
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("hosted: store unreachable: no database")
	}
	timeout, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.db.PingContext(timeout); err != nil {
		return fmt.Errorf("hosted: store unreachable: %w", err)
	}
	return nil
}

// serveHealthz is liveness: it always answers, whatever the store is
// doing, so the platform can tell a dead process from a sick dependency.
func (s *Server) serveHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// upstreamCacheTTL is how long /readyz reuses the last backend probe
// result. The probe is a live call against the shared key's quota, so a
// loop on the public endpoint must not become a loop on the backend.
const upstreamCacheTTL = 45 * time.Second

// serveReadyz is readiness: the store must answer, and so must the
// journey backend probe when one is configured. Either failure keeps the
// replica out of rotation. The probe result is cached for upstreamCacheTTL.
func (s *Server) serveReadyz(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	if s.readyUpstream != nil {
		if err := s.cachedUpstream(r.Context()); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// cachedUpstream runs the backend probe at most once per upstreamCacheTTL,
// reusing the last result in between. The clock is the server's, so tests
// drive it with a fake.
func (s *Server) cachedUpstream(ctx context.Context) error {
	now := s.clock()
	s.upstreamMu.Lock()
	defer s.upstreamMu.Unlock()
	if !s.upstreamAt.IsZero() && now.Sub(s.upstreamAt) < upstreamCacheTTL {
		return s.upstreamErr
	}
	s.upstreamErr = s.readyUpstream(ctx)
	s.upstreamAt = now
	return s.upstreamErr
}

// ReachableBackend returns a readiness probe for the journey backend that
// spends no quota: a direct GET of a tiny metadata document with the key
// in its header, outside the cached client, the limiter and caller
// budgets. A failing probe fails readiness without failing a request. A
// rejected key (401/403) fails too, so a bad key shows up as not ready;
// a throttled backend (429) still counts as reachable.
func ReachableBackend(baseURL, apiKey string, client *http.Client) func(context.Context) error {
	baseURL = strings.TrimSuffix(baseURL, "/")
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	return func(ctx context.Context) error {
		if apiKey == "" {
			return fmt.Errorf("hosted: backend unreachable: no key")
		}
		timeout, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(timeout, http.MethodGet, baseURL+"/Line/Meta/Modes", nil)
		if err != nil {
			return fmt.Errorf("hosted: backend unreachable: %w", err)
		}
		req.Header.Set("app_key", apiKey)
		// The backend edge answers 403 to Go's default user agent, so the
		// probe sends the same agent as the cached client.
		req.Header.Set("User-Agent", tfl.UserAgent)
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("hosted: backend unreachable: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("hosted: backend unreachable: status %d", resp.StatusCode)
		}
		if resp.StatusCode >= 500 {
			return fmt.Errorf("hosted: backend unreachable: status %d", resp.StatusCode)
		}
		return nil
	}
}
