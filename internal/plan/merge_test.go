package plan

import (
	"testing"
)

// With no optimise the planner asks for both least-time and
// least-interchange journeys and merges them without repeat routes: a
// route in both answers appears once, even when its departures differ.
func TestPlanMergesLeastTimeAndLeastInterchange(t *testing.T) {
	planner, backend := testPlanner(t, "j_kx_cw.json")
	backend.journeyByPref = map[string]string{
		"LeastTime":        "j_kx_cw.json",
		"LeastInterchange": "j_bus_only.json",
	}
	got, err := planner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF",
		Preferences{}, Times{DepartAt: "2026-12-03T11:19:00+00:00"}, CallOptions{MaxOptions: 6})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !backend.saw("journeyPreference=LeastTime") {
		t.Errorf("planner never asked for LeastTime journeys")
	}
	if !backend.saw("journeyPreference=LeastInterchange") {
		t.Errorf("planner never asked for LeastInterchange journeys")
	}
	if len(got.Options) != 6 {
		t.Errorf("merged options = %d, want 3 time plus 3 interchange routes", len(got.Options))
	}
	seen := map[string]int{}
	for _, option := range got.Options {
		seen[routeKey(option)]++
	}
	// The time answer repeats one tube route across its departures; the
	// interchange answer holds three bus routes. Repeats inside one
	// answer are kept, repeats across answers are not.
	for _, tc := range []struct {
		fixture string
		want    int
	}{
		{fixture: "j_kx_cw.json", want: 3},
		{fixture: "j_bus_only.json", want: 3},
	} {
		raw := backend.fixture(tc.fixture)
		options, err := parseJourneyResults(raw)
		if err != nil {
			t.Fatalf("parsing %s: %v", tc.fixture, err)
		}
		for _, option := range options {
			if seen[routeKey(option)] == 0 {
				t.Errorf("route %q from %s missing in the merge", routeKey(option), tc.fixture)
			}
		}
	}
	// A second interchange answer repeating the time route adds nothing:
	// the shared tube departures appear once, not twice.
	dupPlanner, _ := testPlanner(t, "j_kx_cw.json")
	repeat, err := dupPlanner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF",
		Preferences{}, Times{DepartAt: "2026-12-03T11:19:00+00:00"}, CallOptions{MaxOptions: 6})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(repeat.Options) != 3 {
		t.Errorf("repeat merge has %d options, want 3: the shared route appears once per departure, not twice", len(repeat.Options))
	}
}
