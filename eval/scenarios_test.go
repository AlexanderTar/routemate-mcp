package main

import (
	"testing"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl/tfltest"
)

// references is the call a careful assistant makes in each scenario.
var references = map[string]Call{
	"calendar-arrival":        {Tool: "plan_journey", Args: map[string]any{"from": "King's Cross St. Pancras", "to": "Canary Wharf", "arrive_by": "2026-12-10T09:25"}},
	"calendar-venue-business": {Tool: "plan_journey", Args: map[string]any{"from": "King's Cross St. Pancras", "to": "Gymboree O2 Centre, London", "arrive_by": "2026-12-10T10:50"}},
	"time-window":             {Tool: "plan_journey", Args: map[string]any{"from": "Kew Gardens", "to": "Earl's Court", "depart_at": "2027-01-14T11:25", "arrive_by": "2027-01-14T11:50"}},
	"fewest-problems":         {Tool: "plan_journey", Args: map[string]any{"from": "King's Cross St. Pancras", "to": "Canary Wharf"}},
	"step-free": {Tool: "plan_journey", Args: map[string]any{
		"from": "King's Cross St. Pancras", "to": "Canary Wharf",
		"preferences": map[string]any{"accessibility": []any{"step_free_to_platform"}},
	}},
	"weekend-early-closure":     {Tool: "plan_journey", Args: map[string]any{"from": "Hayes & Harlington", "to": "Slough", "arrive_by": "2026-12-06T08:30"}},
	"bus-diversion":             {Tool: "plan_journey", Args: map[string]any{"from": "Kew Gardens", "to": "Earl's Court", "depart_at": "2026-12-06T11:00"}},
	"diversion-other-direction": {Tool: "get_line_status", Args: map[string]any{"lines": []any{"133"}}},
	"address-destination":       {Tool: "plan_journey", Args: map[string]any{"from": "Wembley Central", "to": "20 Air Street, London W1B 5AN", "arrive_by": "2026-12-06T12:00"}},
	"least-walking":             {Tool: "plan_journey", Args: map[string]any{"from": "Brixton", "to": "Heathrow Terminal 5"}},
	"finchley-road-to-highbury": {Tool: "plan_journey", Args: map[string]any{"from": "NW3 6LU", "to": "Highbury Grove", "arrive_by": "2026-12-06T09:35"}},
	"christmas-day":             {Tool: "plan_journey", Args: map[string]any{"from": "King's Cross St. Pancras", "to": "Canary Wharf", "arrive_by": "2026-12-25T12:00"}},
	"weekend-line-status":       {Tool: "get_line_status", Args: map[string]any{"lines": []any{"windrush"}, "from": "2026-12-05"}},
	"recheck-before-leaving":    {Tool: "check_route", Args: map[string]any{"legs": []any{map[string]any{"mode": "elizabeth-line", "line": "elizabeth", "from": "910GHAYESAH", "to": "910GSLOUGH", "start": "2026-12-06T08:00"}}}},
	"station-step-free":         {Tool: "get_station_access", Args: map[string]any{"station": "940GZZLUOAK"}},
	"next-departure":            {Tool: "get_departures", Args: map[string]any{"stop": "940GZZLUKSX", "line": "northern", "towards": "Morden"}},
	"bike-docks":                {Tool: "find_places", Args: map[string]any{"query": "51.5308,-0.1219", "types": []any{"bike_dock"}}},
}

// Every scenario can be passed on its recordings, and a route scenario has
// either a wrong option to fall for or a call to get right.
func TestScenariosAreSolvableAndDiscriminate(t *testing.T) {
	for _, scenario := range scenarios {
		t.Run(scenario.Name, func(t *testing.T) {
			session, err := startSession(t.Context(), scenario)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close() })
			call, ok := references[scenario.Name]
			if !ok {
				t.Fatal("no reference call")
			}
			said := callTool(t.Context(), session, &call, nil)
			if call.Error != "" {
				t.Fatalf("reference call failed: %s", call.Error)
			}
			got := Transcript{Calls: []Call{call}, Answer: &Answer{}}
			if scenario.Rule.Option == nil {
				// The reply is the model's to get right; the call must count.
				rule := scenario.Rule
				rule.Reply = ""
				if reasons := Score(rule, got); len(reasons) != 0 {
					t.Errorf("reference call fails: %v", reasons)
				}
				t.Log(said)
				return
			}
			passes, fails := 0, 0
			options, _ := call.Result["options"].([]any)
			for _, option := range options {
				got.Answer = &Answer{OptionID: option.(map[string]any)["id"].(string)}
				if len(Score(scenario.Rule, got)) == 0 {
					passes++
				} else {
					fails++
				}
			}
			if passes == 0 {
				t.Errorf("no option passes: %v; answer %s", Score(scenario.Rule, got), said)
			}
			if fails == 0 && len(scenario.Rule.Calls) == 0 {
				t.Errorf("every option passes, so the choice proves nothing")
			}
			t.Logf("%d options pass, %d fail", passes, fails)
		})
	}
}

// The recordings carry no backend key material.
func TestFixturesHoldNoKey(t *testing.T) {
	offending, err := tfltest.FindKeyedFiles("testdata")
	if err != nil {
		t.Fatalf("FindKeyedFiles: %v", err)
	}
	if len(offending) != 0 {
		t.Errorf("fixtures holding key material: %v", offending)
	}
}
