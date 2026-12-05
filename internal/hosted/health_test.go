package hosted

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Probes is what the container platform checks: liveness answers whatever
// the store is doing, readiness only when the store answers.
func TestProbes(t *testing.T) {
	openStore := func(t *testing.T) *Store {
		t.Helper()
		s, err := Open(":memory:")
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	closedStore := func(t *testing.T) *Store {
		t.Helper()
		s, err := Open(":memory:")
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		return s
	}
	get := func(t *testing.T, srv *Server, path string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec.Code
	}

	cases := []struct {
		name  string
		path  string
		store func(*testing.T) *Store
		want  int
	}{
		{"healthz answers with the store up", "/healthz", func(t *testing.T) *Store { return openStore(t) }, http.StatusOK},
		{"healthz answers with the store down", "/healthz", func(t *testing.T) *Store { return closedStore(t) }, http.StatusOK},
		{"readyz answers with the store up", "/readyz", func(t *testing.T) *Store { return openStore(t) }, http.StatusOK},
		{"readyz refuses with the store down", "/readyz", func(t *testing.T) *Store { return closedStore(t) }, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := get(t, New(tc.store(t), Options{}), tc.path); got != tc.want {
				t.Errorf("GET %s = %d, want %d", tc.path, got, tc.want)
			}
		})
	}
}

// The backend probe decides readiness without touching caller budgets: a
// failing backend keeps the replica out of rotation, a missing probe does
// not.
func TestReadyzBackendProbe(t *testing.T) {
	openStore := func(t *testing.T) *Store {
		t.Helper()
		s, err := Open(":memory:")
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	cases := []struct {
		name  string
		probe func(context.Context) error
		want  int
	}{
		{"no probe is ready", nil, http.StatusOK},
		{"healthy backend is ready", func(context.Context) error { return nil }, http.StatusOK},
		{"sick backend is not ready", func(context.Context) error { return errors.New("boom") }, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := New(openStore(t), Options{})
			srv.readyUpstream = tc.probe
			req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("GET /readyz = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

// The readiness backend probe is cached so a loop on /readyz cannot spend
// the shared key's quota: rapid readyz hits reuse the last probe result,
// and the cache expires after upstreamCacheTTL so a transient failure or
// recovery is picked up.
func TestReadyzCachesBackendProbe(t *testing.T) {
	openStore := func(t *testing.T) *Store {
		t.Helper()
		s, err := Open(":memory:")
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	now := time.Now()
	calls := 0
	sick := false
	srv := New(openStore(t), Options{})
	srv.now = func() time.Time { return now }
	srv.readyUpstream = func(context.Context) error {
		calls++
		if sick {
			return errors.New("boom")
		}
		return nil
	}
	hit := func() int {
		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec.Code
	}
	for i := 0; i < 5; i++ {
		if code := hit(); code != http.StatusOK {
			t.Fatalf("GET /readyz = %d, want %d", code, http.StatusOK)
		}
	}
	if calls != 1 {
		t.Fatalf("5 rapid /readyz = %d backend calls, want 1 cached probe", calls)
	}
	// A backend failure inside the TTL stays cached: the replica keeps
	// reporting the last result instead of spending quota per hit.
	sick = true
	if code := hit(); code != http.StatusOK {
		t.Fatalf("GET /readyz with a fresh failure inside the TTL = %d, want cached %d", code, http.StatusOK)
	}
	if calls != 1 {
		t.Fatalf("cached /readyz = %d backend calls, want 1", calls)
	}
	// Past the TTL the probe runs again and the new result shows up.
	now = now.Add(upstreamCacheTTL + time.Second)
	if code := hit(); code != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz past the TTL = %d, want %d", code, http.StatusServiceUnavailable)
	}
	if calls != 2 {
		t.Errorf("expired /readyz = %d backend calls, want 2 re-probed", calls)
	}
}

// The direct backend probe sends the key as a header and spends no counted
// quota: it never touches the cached client. A backend answering 503 keeps
// the replica out of rotation; anything below 500 is reachable enough,
// except a rejected key, which must fail readiness so a misconfigured
// deploy shows up instead of reporting ready with a key that can never
// serve journeys.
func TestReachableBackendProbe(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		wantErr bool
	}{
		{"healthy backend is reachable", http.StatusOK, false},
		{"throttled backend is reachable", http.StatusTooManyRequests, false},
		{"rejected key is not ready", http.StatusUnauthorized, true},
		{"forbidden key is not ready", http.StatusForbidden, true},
		{"broken backend is not", http.StatusServiceUnavailable, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotKey, gotURL string
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotKey = r.Header.Get("app_key")
				gotURL = r.URL.String()
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(backend.Close)
			probe := ReachableBackend(backend.URL, "test-key", backend.Client())
			if probe == nil {
				t.Fatal("ReachableBackend = nil, want a probe")
			}
			if err := probe(t.Context()); (err != nil) != tc.wantErr {
				t.Errorf("probe against a %d backend err = %v, wantErr %v", tc.status, err, tc.wantErr)
			}
			if gotKey != "test-key" {
				t.Errorf("backend saw app_key header = %q, want the key", gotKey)
			}
			if strings.Contains(gotURL, "test-key") {
				t.Errorf("backend saw the key in the URL %q, want header only", gotURL)
			}
		})
	}
	if err := ReachableBackend("https://api.example.com", "", nil)(t.Context()); err == nil {
		t.Error("probe without a key = nil, want an error")
	}
}

// The backend edge answers 403 to Go's default user agent, so the probe
// must send RouteMate's like the cached client does: a backend that
// rejects the default agent must still see the probe as reachable.
func TestReachableBackendSendsRouteMateUserAgent(t *testing.T) {
	var gotUA string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		if gotUA != tfl.UserAgent {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backend.Close)
	probe := ReachableBackend(backend.URL, "test-key", backend.Client())
	if err := probe(t.Context()); err != nil {
		t.Fatalf("probe against a UA-gating backend err = %v (sent User-Agent %q), want nil", err, gotUA)
	}
	if gotUA != tfl.UserAgent {
		t.Errorf("probe sent User-Agent %q, want the tfl client's %q", gotUA, tfl.UserAgent)
	}
}
