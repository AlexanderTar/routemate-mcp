package plan

import (
	"testing"
	"time"
)

func testOption(depart, arrive time.Time, legs []Leg, fare *int) Option {
	return Option{Depart: depart, Arrive: arrive, Legs: legs, Fare: fare}
}

func pence(p int) *int { return &p }

// Red probe for waiting time: the same Victoria route leaving at 11:02
// (25 min) must outrank the 11:55 departure (23 min) when the traveller
// wants to leave at 11:00. Duration alone picks the later one.
func TestValidatePrefersCloserDeparture(t *testing.T) {
	early := testOption(
		time.Date(2026, time.December, 3, 11, 2, 0, 0, time.UTC),
		time.Date(2026, time.December, 3, 11, 27, 0, 0, time.UTC),
		[]Leg{{Mode: "tube", Line: "victoria", From: "A", To: "B"}}, nil)
	late := testOption(
		time.Date(2026, time.December, 3, 11, 55, 0, 0, time.UTC),
		time.Date(2026, time.December, 3, 12, 18, 0, 0, time.UTC),
		[]Leg{{Mode: "tube", Line: "victoria", From: "A", To: "B"}}, nil)
	window := windowFor(t, "2026-12-03T11:00:00+00:00", "")
	kept, _ := validateOptions([]Option{late, early}, window, 0)
	if len(kept) != 2 {
		t.Fatalf("kept %d options, want 2", len(kept))
	}
	if !kept[0].Depart.Equal(early.Depart) {
		t.Errorf("first option departs %v, want the closer 11:02 departure first", kept[0].Depart.Format("15:04"))
	}
}

// Each named weight decides its case: without that weight the faster or
// more walking-heavy option would win, with it the slower cheaper or
// more direct one does. Departures match, so waiting cannot decide.
func TestValidateRanksByCompoundScore(t *testing.T) {
	day := time.Date(2026, time.December, 3, 11, 19, 0, 0, time.UTC)
	tube := func(line string, n int) []Leg {
		legs := make([]Leg, 0, n)
		for i := 0; i < n; i++ {
			legs = append(legs, Leg{Mode: "tube", Line: line, From: line + string(rune('A'+i)), To: line + string(rune('B'+i))})
		}
		return legs
	}
	for _, tc := range []struct {
		name       string
		fast, slow Option
	}{
		{
			name: "a change costs minutes",
			fast: testOption(day, day.Add(20*time.Minute), tube("fast", 3), pence(200)),
			slow: testOption(day, day.Add(30*time.Minute), tube("direct", 1), pence(200)),
		},
		{
			name: "a pound costs minutes",
			fast: testOption(day, day.Add(20*time.Minute), tube("fast", 2), pence(500)),
			slow: testOption(day, day.Add(25*time.Minute), tube("slow", 2), pence(100)),
		},
		{
			name: "a walking minute weighs more than one in-vehicle",
			fast: testOption(day, day.Add(28*time.Minute), []Leg{
				{Mode: "tube", Line: "fast", From: "A", To: "B"},
				{Mode: "walking", DurationMin: 20},
			}, pence(200)),
			slow: testOption(day, day.Add(30*time.Minute), tube("direct", 1), pence(200)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := windowFor(t, "2026-12-03T11:00:00+00:00", "")
			kept, _ := validateOptions([]Option{tc.fast, tc.slow}, window, 0)
			if len(kept) != 2 {
				t.Fatalf("kept %d options, want 2", len(kept))
			}
			if routeKey(kept[0]) != routeKey(tc.slow) {
				t.Errorf("first option = %q, want the slower %q first", routeKey(kept[0]), routeKey(tc.slow))
			}
		})
	}
}

func TestValidateKeepsBestsPastCap(t *testing.T) {
	day := time.Date(2026, time.December, 3, 11, 19, 0, 0, time.UTC)
	mk := func(min, changes int, fare *int, line string) Option {
		legs := make([]Leg, 0, changes+1)
		for i := 0; i <= changes; i++ {
			legs = append(legs, Leg{Mode: "tube", Line: line, From: line + string(rune('A'+i)), To: line + string(rune('B'+i))})
		}
		return testOption(day, day.Add(time.Duration(min)*time.Minute), legs, fare)
	}
	fastest := mk(15, 2, pence(500), "fast")
	fewest := mk(40, 0, pence(400), "direct")
	cheapest := mk(45, 2, pence(100), "cheap")
	mid1 := mk(20, 1, pence(300), "mid1")
	mid2 := mk(22, 1, pence(320), "mid2")
	window := windowFor(t, "2026-12-03T11:00:00+00:00", "2026-12-03T13:00:00+00:00")
	kept, _ := validateOptions([]Option{mid1, mid2, fastest, fewest, cheapest}, window, 3)
	if len(kept) < 3 {
		t.Fatalf("kept %d options, want at least 3", len(kept))
	}
	has := func(want Option) bool {
		for _, option := range kept {
			if routeKey(option) == routeKey(want) {
				return true
			}
		}
		return false
	}
	for _, want := range []Option{fastest, fewest, cheapest} {
		if !has(want) {
			t.Errorf("best route %q missing after the cap", routeKey(want))
		}
	}
	// The capped list stays in ranked order: the top-scored balanced
	// option comes first, not after the kept bests.
	kept4, _ := validateOptions([]Option{mid1, mid2, fastest, fewest, cheapest}, window, 4)
	if len(kept4) != 4 {
		t.Fatalf("kept %d options with cap 4, want 4", len(kept4))
	}
	for i := 1; i < len(kept4); i++ {
		if rankLess(kept4[i], kept4[i-1], window, "balanced") {
			t.Errorf("capped option %d (%q) outranks option %d (%q): not in ranked order", i, routeKey(kept4[i]), i-1, routeKey(kept4[i-1]))
		}
	}
}

// A cycle-only option must not take the fastest or fewest-changes bests
// from public transport: with no fare and a single leg it would always
// win both, and the fastest public-transport route would drop out of a
// tight cap.
func TestValidateKeepsPublicTransportBests(t *testing.T) {
	day := time.Date(2026, time.December, 3, 11, 19, 0, 0, time.UTC)
	tube := func(line string) []Leg {
		return []Leg{
			{Mode: "tube", Line: line, From: line + "A", To: line + "B"},
			{Mode: "tube", Line: line, From: line + "B", To: line + "C"},
		}
	}
	cycle := testOption(day, day.Add(32*time.Minute), []Leg{{Mode: "cycle", From: "A", To: "B"}}, nil)
	jubilee := testOption(day, day.Add(47*time.Minute), tube("jubilee"), pence(350))
	metro := testOption(day, day.Add(51*time.Minute), tube("metro"), pence(310))
	window := windowFor(t, "2026-12-03T11:00:00+00:00", "2026-12-03T13:00:00+00:00")
	kept, _ := validateOptions([]Option{cycle, jubilee, metro}, window, 2)
	if len(kept) != 2 {
		t.Fatalf("kept %d options with cap 2, want 2", len(kept))
	}
	for _, option := range kept {
		if routeKey(option) == routeKey(cycle) {
			t.Errorf("capped list holds the cycle-only option instead of a public-transport best")
		}
	}
	has := func(want Option) bool {
		for _, option := range kept {
			if routeKey(option) == routeKey(want) {
				return true
			}
		}
		return false
	}
	if !has(jubilee) {
		t.Errorf("fastest public-transport route %q missing after the cap", routeKey(jubilee))
	}
}

// Arrive-by-only windows count earliness past a grace period: a few
// minutes early is a buffer and keeps a shorter route first, while a
// ride hours early must not outrank an on-time option a minute longer.
func TestValidatePrefersOnTimeArrival(t *testing.T) {
	tube := func(line string) []Leg {
		return []Leg{{Mode: "tube", Line: line, From: line + "A", To: line + "B"}}
	}
	arrive := time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
	mk := func(early time.Duration, minutes int, line string) Option {
		end := arrive.Add(-early)
		return testOption(end.Add(-time.Duration(minutes)*time.Minute), end, tube(line), pence(200))
	}
	for _, tc := range []struct {
		name        string
		early, late Option
		wantFirst   Option
	}{
		{
			name:      "seven minutes early keeps the shorter route first",
			early:     mk(7*time.Minute, 30, "early"),
			late:      mk(0, 31, "late"),
			wantFirst: mk(7*time.Minute, 30, "early"),
		},
		{
			name:      "three hours early loses to an on-time option a minute longer",
			early:     mk(3*time.Hour, 29, "early"),
			late:      mk(0, 30, "late"),
			wantFirst: mk(0, 30, "late"),
		},
		{
			name:      "past the grace period the earlier ride loses its edge",
			early:     mk(25*time.Minute, 30, "early"),
			late:      mk(0, 31, "late"),
			wantFirst: mk(0, 31, "late"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := windowFor(t, "", "2026-12-03T12:00:00+00:00")
			kept, _ := validateOptions([]Option{tc.late, tc.early}, window, 0)
			if len(kept) != 2 {
				t.Fatalf("kept %d options, want 2", len(kept))
			}
			if routeKey(kept[0]) != routeKey(tc.wantFirst) {
				t.Errorf("first option = %q, want %q first", routeKey(kept[0]), routeKey(tc.wantFirst))
			}
		})
	}
}

func TestExplicitCheapestSortsByFare(t *testing.T) {
	planner, backend := testPlanner(t, "j_kx_cw_multimodal.json")
	backend.journeyByPref = map[string]string{
		"LeastTime":        "j_kx_cw_multimodal.json",
		"LeastInterchange": "j_kx_cw_multimodal.json",
	}
	got, err := planner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF",
		Preferences{Optimise: "cheapest"}, Times{DepartAt: "2026-12-03T11:19:00+00:00"}, CallOptions{MaxOptions: 6})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(got.Options) == 0 {
		t.Fatalf("no options")
	}
	if got.Options[0].Fare == nil || *got.Options[0].Fare != 185 {
		t.Errorf("first option fare = %v, want the cheapest 185p bus route first", got.Options[0].Fare)
	}
}
