package plan

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuildQuery(t *testing.T) {
	now := time.Date(2026, time.December, 3, 15, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		from      string
		to        string
		prefs     Preferences
		times     Times
		opts      CallOptions
		wantParts []string
		notParts  []string
		check     func(t *testing.T, q Query)
	}{
		{
			name: "depart only without preferences uses multimodal defaults",
			from: "940GZZLUKSX",
			to:   "940GZZDLXXX",
			times: Times{
				DepartAt: "2026-12-03T11:19:00+00:00",
			},
			wantParts: []string{
				"date=20261203", "time=1119", "timeIs=Departing",
				"useMultiModalCall=true",
			},
			notParts: []string{"mode=", "accessibilityPreference="},
			check: func(t *testing.T, q Query) {
				t.Helper()
				if !q.Applied.MultiModal {
					t.Errorf("applied.MultiModal = false, want true")
				}
				if q.Applied.DepartAt == "" || q.Applied.ArriveBy != "" {
					t.Errorf("applied times = %+v, want depart set and arrive empty", q.Applied)
				}
			},
		},
		{
			name: "arrive by with via max options and full detail",
			from: "940GZZLUKSX",
			to:   "940GZZDLXXX",
			times: Times{
				ArriveBy: "2026-12-06T14:00:00+00:00",
			},
			opts: CallOptions{Via: "940GZZLUBND", MaxOptions: 5, Detail: "full"},
			wantParts: []string{
				"date=20261206", "time=1400", "timeIs=Arriving",
				"via=940GZZLUBND",
			},
			check: func(t *testing.T, q Query) {
				t.Helper()
				if q.Applied.Via != "940GZZLUBND" {
					t.Errorf("applied.Via = %q, want 940GZZLUBND", q.Applied.Via)
				}
				if q.Applied.MaxOptions != 5 || q.Applied.Detail != "full" {
					t.Errorf("applied options = %+v, want max 5 and full detail", q.Applied)
				}
			},
		},
		{
			name: "depart and arrive together plan arriving by",
			from: "940GZZLUKSX",
			to:   "940GZZDLXXX",
			times: Times{
				DepartAt: "2026-12-06T10:00:00+00:00",
				ArriveBy: "2026-12-06T14:00:00+00:00",
			},
			wantParts: []string{"timeIs=Arriving", "date=20261206", "time=1400"},
			check: func(t *testing.T, q Query) {
				t.Helper()
				if q.Applied.DepartAt == "" || q.Applied.ArriveBy == "" {
					t.Errorf("applied times = %+v, want both set", q.Applied)
				}
			},
		},
		{
			name:  "only modes restrict the mode parameter",
			from:  "940GZZLUKSX",
			to:    "940GZZDLXXX",
			prefs: Preferences{ModesOnly: []string{"bus", "tube"}},
			times: Times{DepartAt: "2026-12-03T11:19:00+00:00"},
			wantParts: []string{
				"mode=bus%2Ctube", "useMultiModalCall=false",
			},
			check: func(t *testing.T, q Query) {
				t.Helper()
				if len(q.Applied.Modes) != 2 {
					t.Errorf("applied.Modes = %v, want the two requested modes", q.Applied.Modes)
				}
				if q.Applied.MultiModal {
					t.Errorf("applied.MultiModal = true, want false under a mode restriction")
				}
			},
		},
		{
			name:  "avoided modes leave the mode parameter without them",
			from:  "940GZZLUKSX",
			to:    "940GZZDLXXX",
			prefs: Preferences{ModesAvoid: []string{"bus"}},
			times: Times{DepartAt: "2026-12-03T11:19:00+00:00"},
			wantParts: []string{
				"useMultiModalCall=false",
			},
			notParts: []string{"mode=bus"},
			check: func(t *testing.T, q Query) {
				t.Helper()
				for _, mode := range q.Applied.Modes {
					if mode == "bus" {
						t.Errorf("applied.Modes contains avoided bus: %v", q.Applied.Modes)
					}
				}
				found := false
				for _, mode := range q.Applied.Modes {
					if mode == "tube" {
						found = true
					}
				}
				if !found {
					t.Errorf("applied.Modes = %v, want tube kept", q.Applied.Modes)
				}
			},
		},
		{
			name:  "avoiding one mode drops every driving mode from the complement",
			from:  "940GZZLUKSX",
			to:    "940GZZDLXXX",
			prefs: Preferences{ModesAvoid: []string{"bus"}},
			times: Times{DepartAt: "2026-12-03T11:19:00+00:00"},
			wantParts: []string{
				"useMultiModalCall=false",
			},
			notParts: []string{
				"private-car", "taxi", "plane", "motorbike-scooter",
				"electric-car", "black-cab-as-driver", "goods-vehicle",
				"private-hire",
			},
			check: func(t *testing.T, q Query) {
				t.Helper()
				for _, mode := range q.Applied.Modes {
					switch mode {
					case "private-car", "taxi", "plane", "motorbike-scooter",
						"electric-car", "black-cab-as-driver", "black-cab-as-customer",
						"goods-vehicle-as-driver", "private-hire-as-customer",
						"private-hire-as-driver", "private-coach-as-customer",
						"private-coach-as-driver":
						t.Errorf("avoiding bus pulled in driving mode %q: %v", mode, q.Applied.Modes)
					}
				}
				for _, keep := range []string{"tube", "walking", "cycle", "overground"} {
					if !slices.Contains(q.Applied.Modes, keep) {
						t.Errorf("applied.Modes = %v, want %q kept", q.Applied.Modes, keep)
					}
				}
			},
		},
		{
			name:  "own bike maps onto the backend cycle preference",
			from:  "940GZZLUKSX",
			to:    "940GZZDLXXX",
			prefs: Preferences{Cycle: "own_bike"},
			times: Times{DepartAt: "2026-12-03T11:19:00+00:00"},
			wantParts: []string{
				"cyclePreference=AllTheWay", "useMultiModalCall=true",
			},
			check: func(t *testing.T, q Query) {
				t.Helper()
				if q.Applied.Cycle != "own_bike" {
					t.Errorf("applied.Cycle = %q, want own_bike echoed", q.Applied.Cycle)
				}
			},
		},
		{
			name:  "own bike adds the cycle mode under a mode restriction",
			from:  "940GZZLUKSX",
			to:    "940GZZDLXXX",
			prefs: Preferences{ModesOnly: []string{"tube"}, Cycle: "own_bike"},
			times: Times{DepartAt: "2026-12-03T11:19:00+00:00"},
			wantParts: []string{
				"mode=cycle%2Ctube", "cyclePreference=AllTheWay",
			},
		},
		{
			name:  "cycle hire adds the cycle-hire mode under a mode restriction",
			from:  "940GZZLUKSX",
			to:    "940GZZDLXXX",
			prefs: Preferences{ModesOnly: []string{"tube"}, Cycle: "cycle_hire"},
			times: Times{DepartAt: "2026-12-03T11:19:00+00:00"},
			wantParts: []string{
				"mode=cycle-hire%2Ctube", "cyclePreference=CycleHire",
			},
		},
		{
			name: "accessibility levels map onto the backend preference",
			from: "940GZZLUKSX",
			to:   "940GZZDLXXX",
			prefs: Preferences{
				Access: []string{"step_free_to_train", "no_escalators"},
			},
			times: Times{DepartAt: "2026-12-03T11:19:00+00:00"},
			wantParts: []string{
				"accessibilityPreference=NoEscalators%2CStepFreeToVehicle",
			},
			check: func(t *testing.T, q Query) {
				t.Helper()
				if len(q.Applied.Access) != 2 {
					t.Errorf("applied.Access = %v, want both levels echoed", q.Applied.Access)
				}
			},
		},
		{
			name: "optimise walking and cycle preferences map onto parameters",
			from: "940GZZLUKSX",
			to:   "940GZZDLXXX",
			prefs: Preferences{
				Optimise:   "fewest_changes",
				MaxWalking: 10,
				WalkSpeed:  "slow",
				Cycle:      "cycle_hire",
			},
			times: Times{DepartAt: "2026-12-03T11:19:00+00:00"},
			wantParts: []string{
				"journeyPreference=LeastInterchange",
				"maxWalkingMinutes=10",
				"walkingSpeed=Slow",
				"cyclePreference=CycleHire",
			},
		},
		{
			name: "coordinates travel escaped in the path",
			from: "51.5308,-0.1240",
			to:   "940GZZDLXXX",
			times: Times{
				DepartAt: "2026-12-03T11:19:00+00:00",
			},
			wantParts: []string{"JourneyResults/51.5308%2C-0.1240/to/"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := BuildQuery(tc.from, tc.to, tc.prefs, tc.times, tc.opts, now)
			if err != nil {
				t.Fatalf("BuildQuery: %v", err)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(got.Path, part) {
					t.Errorf("path %q lacks %q", got.Path, part)
				}
			}
			for _, part := range tc.notParts {
				if strings.Contains(got.Path, part) {
					t.Errorf("path %q unexpectedly holds %q", got.Path, part)
				}
			}
			if !strings.HasPrefix(got.Path, "/Journey/JourneyResults/") {
				t.Errorf("path %q has the wrong endpoint", got.Path)
			}
			if tc.check != nil {
				tc.check(t, got)
			}
		})
	}
}

func TestBuildQueryRejectsBadInput(t *testing.T) {
	now := time.Date(2026, time.December, 3, 15, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		prefs Preferences
		times Times
		opts  CallOptions
	}{
		{name: "arrive before depart", times: Times{
			DepartAt: "2026-12-06T14:00:00+00:00",
			ArriveBy: "2026-12-06T10:00:00+00:00",
		}},
		{name: "unknown optimise", prefs: Preferences{Optimise: "quickest"}},
		{name: "unknown access", prefs: Preferences{Access: []string{"no_pigeons"}}},
		{name: "negative walking", prefs: Preferences{MaxWalking: -5}},
		{name: "unknown walk speed", prefs: Preferences{WalkSpeed: "brisk"}},
		{name: "unknown cycle", prefs: Preferences{Cycle: "unicycle"}},
		{name: "unknown detail", opts: CallOptions{Detail: "verbose"}},
		{name: "negative max options", opts: CallOptions{MaxOptions: -1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildQuery("940GZZLUKSX", "940GZZDLXXX", tc.prefs, tc.times, tc.opts, now); err == nil {
				t.Errorf("BuildQuery accepted invalid input")
			}
		})
	}
}
