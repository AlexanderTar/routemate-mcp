package plan

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// tokenBudget caps a condensed answer in estimated tokens (bytes/4).
const tokenBudget = 2000

// wire is the answer as the agent reads it.
type wire struct {
	Options []map[string]any `json:"options"`
}

// condenseFixture plans one recorded journey and returns the answer both
// as JSON bytes and decoded, with the store holding its route ids.
func condenseFixture(t *testing.T, fixture, departAt string) ([]byte, wire, *TokenStore) {
	t.Helper()
	planner, _ := testPlanner(t, fixture)
	// Condense tests read fixed positions, so ask for fastest order, not
	// the balanced compound ranking.
	got, err := planner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF",
		Preferences{Optimise: "fastest"}, Times{DepartAt: departAt}, CallOptions{MaxOptions: 6})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	now := time.Date(2026, time.December, 3, 11, 0, 0, 0, time.UTC)
	store := testTokenStore()
	res, err := CondenseResult(got, Preferences{}, nil, now, store, "test")
	if err != nil {
		t.Fatalf("CondenseResult: %v", err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshalling the answer: %v", err)
	}
	var out wire
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding the answer: %v", err)
	}
	return raw, out, store
}

func TestCondenseLargestFixtureFitsBudget(t *testing.T) {
	raw, got, store := condenseFixture(t, "j_kx_cw_multimodal.json", "2026-12-03T11:19:00+00:00")
	if len(got.Options) != 6 {
		t.Fatalf("answer has %d options, want 6", len(got.Options))
	}
	if tokens := len(raw) / 4; tokens > tokenBudget {
		t.Errorf("answer is ~%d tokens (%d bytes), want at most %d", tokens, len(raw), tokenBudget)
	}
	for i, option := range got.Options {
		for _, field := range []string{
			"id", "summary", "depart", "arrive", "duration_min", "walking_min", "changes",
			"fare_pence", "modes", "step_free", "worst_severity", "legs", "boarding", "route_token",
		} {
			if _, ok := option[field]; !ok {
				t.Errorf("option %d has no %q field", i, field)
			}
		}
		signed, _ := option["route_token"].(string)
		if token, err := store.Lookup(signed, time.Date(2026, time.December, 3, 11, 0, 0, 0, time.UTC)); err != nil {
			t.Errorf("option %d route token: %v", i, err)
		} else if legs, _ := option["legs"].([]any); len(token.Legs) != len(legs) {
			t.Errorf("option %d token has %d legs, want %d", i, len(token.Legs), len(legs))
		}
	}
}

// The expected values are read from the recorded journeys.
func TestCondenseMatchesFixtures(t *testing.T) {
	for _, tc := range []struct {
		name, fixture, departAt string
		index                   int
		depart, arrive          string
		duration, walking       float64
		changes                 float64
		fare                    any
		modes                   []string
	}{
		{
			name: "two rides", fixture: "j_kx_cw_multimodal.json", departAt: "2026-12-03T11:19:00+00:00",
			depart: "2026-12-03T11:22:00+00:00", arrive: "2026-12-03T11:46:00+00:00",
			duration: 24, changes: 1, fare: 310.0, modes: []string{"tube"},
		},
		{
			name: "cycle has no fare", fixture: "j_kx_cw_multimodal.json", departAt: "2026-12-03T11:19:00+00:00",
			index: 4, depart: "2026-12-03T11:21:00+00:00", arrive: "2026-12-03T11:58:00+00:00",
			duration: 37, fare: nil, modes: []string{"cycle"},
		},
		{
			name: "walking is not a change", fixture: "j_bx_t5.json", departAt: "2026-12-03T11:19:00+00:00",
			depart: "2026-12-03T11:20:00+00:00", arrive: "2026-12-03T12:16:00+00:00",
			duration: 56, walking: 10, changes: 2, fare: 2910.0,
			modes: []string{"tube", "walking", "national-rail"},
		},
		{
			name: "cable car runs to a timetable", fixture: "j_cablecar.json", departAt: "2026-12-03T11:19:00+00:00",
			depart: "2026-12-03T11:30:00+00:00", arrive: "2026-12-03T11:37:00+00:00",
			duration: 7, fare: 700.0, modes: []string{"cable-car"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got, _ := condenseFixture(t, tc.fixture, tc.departAt)
			// Ranking reorders options, so find the expected departure
			// rather than a fixed index.
			var option map[string]any
			for _, candidate := range got.Options {
				if candidate["depart"] == tc.depart && candidate["arrive"] == tc.arrive {
					option = candidate
					break
				}
			}
			if option == nil {
				t.Fatalf("no option departs %s arriving %s in %+v", tc.depart, tc.arrive, got.Options)
			}
			for field, want := range map[string]any{
				"depart": tc.depart, "arrive": tc.arrive, "duration_min": tc.duration,
				"walking_min": tc.walking, "changes": tc.changes, "fare_pence": tc.fare,
			} {
				if option[field] != want {
					t.Errorf("%s = %v, want %v", field, option[field], want)
				}
			}
			var modes []string
			list, _ := option["modes"].([]any)
			for _, mode := range list {
				modes = append(modes, mode.(string))
			}
			if !slices.Equal(modes, tc.modes) {
				t.Errorf("modes = %v, want %v", modes, tc.modes)
			}
			// National Rail and the cable car have timetable times only and
			// no live status: the agent must not read them as running well.
			legs, _ := option["legs"].([]any)
			for _, item := range legs {
				leg := item.(map[string]any)
				scheduled := leg["mode"] == "national-rail" || leg["mode"] == "cable-car"
				for _, flag := range []string{"timetable_only", "status_unknown"} {
					if got := leg[flag] == true; got != scheduled {
						t.Errorf("%v leg %s = %v, want %v", leg["mode"], flag, got, scheduled)
					}
				}
			}
		})
	}
}

func TestCondenseTimesAreLondonTime(t *testing.T) {
	start := time.Date(2026, time.July, 1, 8, 0, 0, 0, time.UTC)
	got := CondenseOptions([]Option{{
		Depart: start, Arrive: start.Add(10 * time.Minute),
		Legs: []Leg{{Mode: "tube", Line: "victoria", Start: start, End: start.Add(10 * time.Minute)}},
	}})[0]
	for name, have := range map[string]string{"depart": got.Depart, "leg start": got.Legs[0].Start} {
		if want := "2026-07-01T09:00:00+01:00"; have != want {
			t.Errorf("%s = %q, want %q", name, have, want)
		}
	}
}

// A closure the validator marked blocking must not read as merely major.
func TestCondenseBlockedOptionIsBlocking(t *testing.T) {
	got := CondenseOptions([]Option{{
		Blocked: true,
		Legs: []Leg{{Mode: "tube", Issues: []issues.Issue{
			{Severity: issues.SeverityMajor, Kind: issues.KindPlannedWork, Text: "part closure"},
		}}},
	}})[0]
	if got.WorstSeverity != string(issues.SeverityBlocking) {
		t.Errorf("worst_severity = %q, want blocking", got.WorstSeverity)
	}
}

func TestCondenseGivesEachIssueTextOnce(t *testing.T) {
	outage := issues.Issue{
		Severity: issues.SeverityMajor, Kind: issues.KindLiftOutage, Text: "No step-free access", Place: "X",
		Validity: ref.Span{
			Start: time.Date(2026, time.July, 1, 8, 0, 0, 0, time.UTC),
			End:   time.Date(2026, time.July, 2, 8, 0, 0, 0, time.UTC),
		},
	}
	crowd := issues.Issue{Severity: issues.SeverityInfo, Kind: issues.KindCrowding, Text: "Quiet"}
	option := Option{Legs: []Leg{{Mode: "tube", Issues: []issues.Issue{outage, crowd}}}}
	res, err := CondenseResult(Result{Options: []Option{option, option}}, Preferences{}, nil, time.Now(), testTokenStore(), "test")
	if err != nil {
		t.Fatalf("CondenseResult: %v", err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got struct {
		Options []struct {
			Legs []struct {
				Issues []map[string]any `json:"issues"`
			} `json:"legs"`
		} `json:"options"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	first, again := got.Options[0].Legs[0].Issues, got.Options[1].Legs[0].Issues
	if first[0]["text"] != outage.Text || first[0]["valid_from"] != "2026-07-01T09:00:00+01:00" || first[0]["valid_to"] != "2026-07-02T09:00:00+01:00" {
		t.Errorf("first outage = %v, want its text and London validity", first[0])
	}
	if _, ok := first[1]["valid_from"]; ok {
		t.Errorf("crowding = %v, want no validity: it has none", first[1])
	}
	for i := range again {
		if _, ok := again[i]["text"]; ok {
			t.Errorf("repeat %d = %v, want no second copy of the text", i, again[i])
		}
		if again[i]["same_as"] == nil || again[i]["same_as"] != first[i]["id"] {
			t.Errorf("repeat %d = %v, want same_as pointing at %v", i, again[i], first[i])
		}
		if again[i]["severity"] != first[i]["severity"] || again[i]["kind"] != first[i]["kind"] {
			t.Errorf("repeat %d = %v, want its own severity and kind", i, again[i])
		}
	}
}
