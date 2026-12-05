package mcpserver

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// A plan answer built on data served stale after a backend failure is dated
// by that data, not by the call, and is not called live.
func TestPlanJourneyDatesStaleData(t *testing.T) {
	clock := &fakeClock{now: testNow}
	backend := newBackend(t)
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}), tfl.WithClock(clock))
	session := connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: clock.Now}))
	answered(t, session, "plan_journey", trip(nil))
	clock.advance(5 * time.Minute)
	backend.fail = []string{"/"}
	got := answered(t, session, "plan_journey", trip(nil))
	if got["retrieved_at"] != "2026-12-03T11:00:00+00:00" {
		t.Errorf("retrieved_at = %v, want the cached 11:00 data time, not the call", got["retrieved_at"])
	}
	if got["confidence"] != "planned" {
		t.Errorf("confidence = %v, want planned for data served after a backend failure", got["confidence"])
	}
}

// A healthy plan an hour after a first one is dated by the fresh live
// feeds, not by the reference lookups cached from the first call.
func TestPlanJourneyHealthyHourLaterDatesNow(t *testing.T) {
	clock := &fakeClock{now: testNow}
	backend := newBackend(t)
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}), tfl.WithClock(clock))
	session := connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: clock.Now}))
	answered(t, session, "plan_journey", trip(nil))
	clock.advance(time.Hour)
	got := answered(t, session, "plan_journey", trip(nil))
	if got["retrieved_at"] != "2026-12-03T12:00:00+00:00" {
		t.Errorf("retrieved_at = %v, want the 12:00 call time, not the cached 11:00 reference data", got["retrieved_at"])
	}
	if got["confidence"] != "live" {
		t.Errorf("confidence = %v, want live for a healthy re-plan", got["confidence"])
	}
}

// A healthy re-check an hour after the plan is dated by the fresh live
// feeds, not by the reference lookups cached from the first call.
func TestCheckRouteHealthyHourLaterDatesNow(t *testing.T) {
	clock := &fakeClock{now: testNow}
	backend := newBackend(t)
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}), tfl.WithClock(clock))
	session := connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: clock.Now}))
	planned := answered(t, session, "plan_journey", trip(nil))
	token := objects(planned["options"])[0]["route_token"]
	answered(t, session, "check_route", map[string]any{"route_token": token})
	clock.advance(time.Hour)
	got := answered(t, session, "check_route", map[string]any{"route_token": token})
	if got["retrieved_at"] != "2026-12-03T12:00:00+00:00" {
		t.Errorf("retrieved_at = %v, want the 12:00 call time, not the cached 11:00 reference data", got["retrieved_at"])
	}
	if got["confidence"] != "live" {
		t.Errorf("confidence = %v, want live for a healthy re-check", got["confidence"])
	}
}

// A re-check answered from data served stale after a backend failure is
// dated by that data, not by the call, and is not called live.
func TestCheckRouteDatesStaleData(t *testing.T) {
	clock := &fakeClock{now: testNow}
	backend := newBackend(t)
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}), tfl.WithClock(clock))
	session := connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: clock.Now}))
	planned := answered(t, session, "plan_journey", trip(nil))
	token := objects(planned["options"])[0]["route_token"]
	answered(t, session, "check_route", map[string]any{"route_token": token})
	clock.advance(5 * time.Minute)
	backend.fail = []string{"/"}
	got := answered(t, session, "check_route", map[string]any{"route_token": token})
	if got["retrieved_at"] != "2026-12-03T11:00:00+00:00" {
		t.Errorf("retrieved_at = %v, want the cached 11:00 data time, not the call", got["retrieved_at"])
	}
	if got["confidence"] != "planned" {
		t.Errorf("confidence = %v, want planned for data served after a backend failure", got["confidence"])
	}
}

// A re-check whose departures fall back to stale data after a backend
// failure is dated by those departures, not by the fresh status: arrivals
// are a live feed.
func TestCheckRouteDatesStaleDepartures(t *testing.T) {
	clock := &fakeClock{now: testNow}
	backend := newBackend(t)
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}), tfl.WithClock(clock))
	session := connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: clock.Now}))
	planned := answered(t, session, "plan_journey", trip(nil))
	token := objects(planned["options"])[0]["route_token"]
	answered(t, session, "check_route", map[string]any{"route_token": token})
	clock.advance(5 * time.Minute)
	backend.fail = []string{"/Arrivals"}
	got := answered(t, session, "check_route", map[string]any{"route_token": token})
	if got["retrieved_at"] != "2026-12-03T11:00:00+00:00" {
		t.Errorf("retrieved_at = %v, want the cached 11:00 departures, not the fresh status", got["retrieved_at"])
	}
	if got["confidence"] != "planned" {
		t.Errorf("confidence = %v, want planned for stale departures", got["confidence"])
	}
}

// fakeClock is a clock the test moves by hand.

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// A place answer is dated by the oldest backend data it used, not by the
// call, and data served after a backend failure is not called live.
func TestFindPlacesDatesTheDataItUsed(t *testing.T) {
	const first, second = "2026-12-03T11:00:00+00:00", "2026-12-03T11:01:00+00:00"
	for _, tc := range []struct {
		name       string
		warm       map[string]any
		later      time.Duration
		down       bool
		args       map[string]any
		retrieved  string
		confidence string
	}{
		{name: "nothing fetched", later: time.Minute, args: map[string]any{"query": "51.5,-0.12"}, retrieved: second, confidence: "live"},
		{name: "cached search", warm: map[string]any{"query": "brixton", "limit": 1}, later: time.Minute, args: map[string]any{"query": "brixton", "limit": 1}, retrieved: first, confidence: "live"},
		{name: "cached search, fresh records", warm: map[string]any{"query": "brixton", "limit": 1}, later: time.Minute, args: map[string]any{"query": "brixton", "limit": 2}, retrieved: first, confidence: "live"},
		{name: "cached id", warm: map[string]any{"query": "HUBBRX"}, later: time.Minute, args: map[string]any{"query": "HUBBRX"}, retrieved: first, confidence: "live"},
		{name: "cached postcode", warm: map[string]any{"query": "SE1 9SG"}, later: time.Minute, args: map[string]any{"query": "SE1 9SG"}, retrieved: first, confidence: "live"},
		{name: "stale after a backend failure", warm: map[string]any{"query": "brixton"}, later: 24*time.Hour + time.Minute, down: true, args: map[string]any{"query": "brixton"}, retrieved: first, confidence: "planned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{now: testNow}
			backend := newBackend(t)
			client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}), tfl.WithClock(clock))
			session := connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: clock.Now}))
			if tc.warm != nil {
				answered(t, session, "find_places", tc.warm)
			}
			clock.advance(tc.later)
			if tc.down {
				backend.fail = []string{"/"}
			}
			got := answered(t, session, "find_places", tc.args)
			if got["retrieved_at"] != tc.retrieved {
				t.Errorf("retrieved_at = %v, want %v", got["retrieved_at"], tc.retrieved)
			}
			if got["confidence"] != tc.confidence {
				t.Errorf("confidence = %v, want %v", got["confidence"], tc.confidence)
			}
		})
	}
}
