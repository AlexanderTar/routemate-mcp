package tfl

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Every upstream call is counted per caller (through the context, so hosted
// budgets can hook in later) and per endpoint class, with cache hits tracked
// separately.
func TestPerCallerCountingAndMetrics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	clock := &fakeClock{now: time.Now()}
	c := New("test-key", WithBaseURL(srv.URL), WithClock(clock))

	alice := WithCaller(t.Context(), "alice")
	bob := WithCaller(t.Context(), "bob")

	journey := "/Journey/JourneyResults/1000013/to/1000026"
	if _, err := c.Get(alice, journey); err != nil {
		t.Fatalf("alice journey: %v", err)
	}
	if _, err := c.Get(alice, journey); err != nil {
		t.Fatalf("alice journey again: %v", err)
	}
	if _, err := c.Get(alice, "/Line/victoria/Status"); err != nil {
		t.Fatalf("alice status: %v", err)
	}
	if _, err := c.Get(bob, "/StopPoint/940GZZLUKSX"); err != nil {
		t.Fatalf("bob stop: %v", err)
	}

	if got, want := c.CallerCounts(), map[string]int{"alice": 2, "bob": 1}; !maps.Equal(got, want) {
		t.Errorf("CallerCounts = %v, want %v", got, want)
	}
	m := c.Metrics()
	if m.Hits != 1 {
		t.Errorf("cache hits = %d, want 1", m.Hits)
	}
	total := 0
	for _, n := range m.Calls {
		total += n
	}
	if total != 3 {
		t.Errorf("endpoint calls = %v (total %d), want 3 upstream calls", m.Calls, total)
	}
	if m.Calls["journey"] != 1 || m.Calls["status"] != 1 || m.Calls["reference"] != 1 {
		t.Errorf("endpoint calls = %v, want one journey, one status and one reference call", m.Calls)
	}
}
