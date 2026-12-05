package mcpserver

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// boardNow is just after the departure boards were recorded.
var boardNow = time.Date(2026, time.December, 3, 11, 23, 30, 0, time.UTC)

func TestGetDepartures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  map[string]any
		count int
		lines []string
		// heading is found in every departure's destination.
		heading string
		note    []string
	}{
		{name: "next few at a station", args: map[string]any{"stop": "940GZZLUKSX"}, count: 8},
		{name: "one line", args: map[string]any{"stop": "940GZZLUKSX", "line": "northern", "limit": 4}, count: 4, lines: []string{"northern"}},
		{name: "towards a place", args: map[string]any{"stop": "940GZZLUKSX", "towards": "morden", "limit": 3}, count: 3, lines: []string{"northern"}, heading: "Morden"},
		{name: "towards, where the board names only destinations", args: map[string]any{"stop": "940GZZDLCAN", "towards": "stratford", "limit": 2}, count: 2, lines: []string{"dlr"}, heading: "Stratford"},
		{name: "bus stop", args: map[string]any{"stop": "490000031S", "line": "133", "limit": 1}, count: 1, lines: []string{"133"}},
		{name: "interchange id", args: map[string]any{"stop": "HUBKGX", "line": "victoria", "limit": 2}, count: 2, lines: []string{"victoria"}},
		{name: "bus stop pair id", args: map[string]any{"stop": "490G000549", "line": "133", "limit": 1}, count: 1, lines: []string{"133"}},
		{name: "line not due here", args: map[string]any{"stop": "940GZZLUKSX", "line": "jubilee"}, count: 0, note: []string{"jubilee", "northern", "victoria"}},
		{name: "no live board", args: map[string]any{"stop": "940GZZALGWP"}, count: 0, note: []string{"No live departures"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := connect(t, testServerAt(t, newBackend(t), boardNow))
			got := answered(t, session, "get_departures", tc.args)
			departures := objects(got["departures"])
			if len(departures) != tc.count {
				t.Fatalf("%d departures, want %d: %v", len(departures), tc.count, departures)
			}
			var previous time.Time
			for _, departure := range departures {
				expected, err := time.Parse(time.RFC3339, departure["expected"].(string))
				if err != nil {
					t.Fatalf("expected time: %v", err)
				}
				if expected.Before(boardNow) || expected.Before(previous) {
					t.Errorf("departure at %v is gone or out of order (previous %v)", expected, previous)
				}
				previous = expected
				if minutes := departure["minutes"].(float64); int(minutes) != int(expected.Sub(boardNow)/time.Minute) {
					t.Errorf("minutes = %v for %v", minutes, expected)
				}
				line := departure["line"].(string)
				if tc.lines != nil && !slices.Contains(tc.lines, line) {
					t.Errorf("departure on %q, want %v", line, tc.lines)
				}
				towards, _ := departure["towards"].(string)
				if towards == "" || !strings.Contains(towards, tc.heading) {
					t.Errorf("towards = %q, want it to name %q", towards, tc.heading)
				}
				if platform, _ := departure["platform"].(string); platform == "" {
					t.Errorf("departure %v lost its platform", departure)
				}
			}
			note, _ := got["note"].(string)
			if (note != "") != (len(tc.note) > 0) {
				t.Errorf("note = %q", note)
			}
			for _, want := range tc.note {
				if !strings.Contains(note, want) {
					t.Errorf("note %q does not mention %q", note, want)
				}
			}
		})
	}
}

// Every refusal says how to fix the call.
func TestGetDeparturesErrorsSayHowToFix(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		fail []string
		want []string
	}{
		{name: "no stop", args: map[string]any{"stop": " "}, want: []string{"stop", "find_places"}},
		{name: "unknown stop", args: map[string]any{"stop": "King's Cross"}, want: []string{"stop", "find_places"}},
		{name: "limit too high", args: map[string]any{"stop": "940GZZLUKSX", "limit": 50}, want: []string{"limit", "1 to 20"}},
		{name: "backend down", args: map[string]any{"stop": "940GZZLUKSX"}, fail: []string{"/"}, want: []string{"unavailable", "retry"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newBackend(t)
			backend.fail = tc.fail
			got := call(t, connect(t, testServerAt(t, backend, boardNow)), "get_departures", tc.args)
			if !got.isError {
				t.Fatalf("answered %s, want an error", got.text)
			}
			for _, want := range tc.want {
				if !strings.Contains(got.text, want) {
					t.Errorf("error %q does not mention %q", got.text, want)
				}
			}
		})
	}
}

// A cached board is dated when it was read, and one served after the
// backend failed is not called live.
func TestGetDeparturesDatesAStaleBoard(t *testing.T) {
	clock := &fakeClock{now: boardNow}
	backend := newBackend(t)
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}), tfl.WithClock(clock))
	session := connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: clock.Now}))
	args := map[string]any{"stop": "940GZZLUKSX"}
	fresh := answered(t, session, "get_departures", args)
	clock.advance(10 * time.Second)
	if cached := answered(t, session, "get_departures", args); cached["retrieved_at"] != fresh["retrieved_at"] {
		t.Errorf("cached retrieved_at = %v, want %v", cached["retrieved_at"], fresh["retrieved_at"])
	}
	clock.advance(2 * time.Minute)
	backend.fail = []string{"/"}
	stale := answered(t, session, "get_departures", args)
	if fresh["confidence"] != "live" || stale["confidence"] != "planned" {
		t.Errorf("confidence = %v then %v, want live then planned", fresh["confidence"], stale["confidence"])
	}
	if stale["retrieved_at"] != fresh["retrieved_at"] {
		t.Errorf("stale retrieved_at = %v, want %v", stale["retrieved_at"], fresh["retrieved_at"])
	}
}
