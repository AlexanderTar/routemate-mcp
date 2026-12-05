package plan

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

func testChecker(t *testing.T, status string, now time.Time) (*Checker, *fakeBackend) {
	t.Helper()
	backend := &fakeBackend{t: t, journey: "j_kx_cw.json", status: status}
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}))
	checker := NewChecker(client)
	checker.Now = func() time.Time { return now }
	return checker, backend
}

func TestCheckRouteBlockedTrip(t *testing.T) {
	now := time.Date(2026, time.December, 6, 10, 0, 0, 0, time.UTC)
	token := RouteToken{
		Version: 1,
		From:    "910GWMBY",
		To:      "940GZZLUOXC",
		Depart:  now.Add(90 * time.Minute),
		Arrive:  now.Add(121 * time.Minute),
		Created: now.Add(-24 * time.Hour),
		Legs: []TokenLeg{
			{
				Line:      "bakerloo",
				Direction: "Outbound",
				From:      "910GWMBY",
				To:        "940GZZLUOXC",
				Stops:     []string{"910GWMBY", "940GZZLUQPS", "940GZZLUOXC"},
				Start:     now.Add(90 * time.Minute),
				End:       now.Add(121 * time.Minute),
			},
		},
	}
	checker, backend := testChecker(t, "line_status_range_weekend_detail.trimmed.json", now)
	got, err := checker.CheckRoute(t.Context(), token)
	if err != nil {
		t.Fatalf("CheckRoute: %v", err)
	}
	if got.Status != RouteBlocked {
		t.Errorf("status = %q, want blocked: the leg runs through Sunday's closure", got.Status)
	}
	if !got.SuggestReplan {
		t.Errorf("suggest_replan = false on a blocked route, want true")
	}
	if len(got.NewIssues) == 0 {
		t.Errorf("new issues is empty, want the closure against an empty snapshot")
	}
	if !backend.saw("/Status/2026-12-06") {
		t.Errorf("checker never fetched ranged status for the future trip")
	}
	if got.Confidence != ConfidencePlanned {
		t.Errorf("confidence = %q, want planned", got.Confidence)
	}
	if got.RetrievedAt == "" || got.ValidForMinutes <= 0 {
		t.Errorf("envelope = %+v, want retrieved_at and positive validity", got)
	}
}

func TestCheckRouteDegradedNewAndOngoing(t *testing.T) {
	now := time.Date(2026, time.December, 3, 11, 0, 0, 0, time.UTC)
	token := RouteToken{
		Version: 1,
		From:    "940GZZLUKSX",
		To:      "940GZZLUCYF",
		Depart:  now.Add(30 * time.Minute),
		Arrive:  now.Add(54 * time.Minute),
		Created: now,
		Legs: []TokenLeg{
			{
				Line:      "northern",
				Direction: "Inbound",
				From:      "940GZZLUKSX",
				To:        "940GZZLULNB",
				Stops:     []string{"940GZZLUKSX", "940GZZLUCHX", "940GZZLULNB"},
				Start:     now.Add(19*time.Minute + 47*time.Second),
				End:       now.Add(40 * time.Minute),
			},
		},
	}
	checker, backend := testChecker(t, "", now)
	first, err := checker.CheckRoute(t.Context(), token)
	if err != nil {
		t.Fatalf("CheckRoute: %v", err)
	}
	if first.Status != RouteDegraded {
		t.Errorf("status = %q, want degraded: the northern leg has minor delays", first.Status)
	}
	if len(first.NewIssues) == 0 {
		t.Fatalf("new issues is empty, want the fresh delay against an empty snapshot")
	}
	if len(first.OngoingIssues) != 0 {
		t.Errorf("ongoing issues = %d against an empty snapshot, want none", len(first.OngoingIssues))
	}
	if backend.saw("/Status/2026") {
		t.Errorf("checker fetched ranged status for a trip within the hour, want now-status")
	}
	againToken := token
	for _, issue := range first.NewIssues {
		againToken.Legs[0].Issues = append(againToken.Legs[0].Issues,
			TokenIssue{Kind: issue.Kind, Line: issue.Line, Place: issue.Place})
	}
	second, err := checker.CheckRoute(t.Context(), againToken)
	if err != nil {
		t.Fatalf("CheckRoute: %v", err)
	}
	if len(second.NewIssues) != 0 {
		t.Errorf("new issues = %d on re-check with a full snapshot, want none", len(second.NewIssues))
	}
	if len(second.OngoingIssues) != len(first.NewIssues) {
		t.Errorf("ongoing issues = %d, want %d", len(second.OngoingIssues), len(first.NewIssues))
	}
	if second.SuggestReplan {
		t.Errorf("suggest_replan = true on a degraded route, want false")
	}
	if len(second.NextDepartures) == 0 {
		t.Errorf("next departures is empty, want leg 1 departures from the arrivals feed")
	}
	if second.DelayMin != 5 {
		t.Errorf("delay_min = %d, want 5: next departure 11:24:47 for a 11:19:47 start", second.DelayMin)
	}
}

// Departures are for the first ride, counted from when the traveller
// reaches the platform. The fixture's next northern trains leave at
// 11:24:47, 11:25:47 and 11:32:47.
func TestCheckRouteDepartures(t *testing.T) {
	now := time.Date(2026, time.December, 3, 11, 0, 0, 0, time.UTC)
	ride := func(start time.Duration) TokenLeg {
		return TokenLeg{
			Mode: "tube", Line: "northern", Direction: "Inbound",
			From: "940GZZLUKSX", To: "940GZZLULNB",
			Start: now.Add(start), End: now.Add(start + 10*time.Minute),
		}
	}
	walk := TokenLeg{Mode: "walking", Start: now.Add(10 * time.Minute), End: now.Add(19 * time.Minute)}
	for _, tc := range []struct {
		name  string
		legs  []TokenLeg
		first string
		delay int
	}{
		{name: "ride within the hour", legs: []TokenLeg{ride(19*time.Minute + 47*time.Second)}, first: "2026-12-03T11:24:47+00:00", delay: 5},
		{name: "walk before the ride", legs: []TokenLeg{walk, ride(19*time.Minute + 47*time.Second)}, first: "2026-12-03T11:24:47+00:00", delay: 5},
		{name: "trains gone before the platform", legs: []TokenLeg{ride(26*time.Minute + 47*time.Second)}, first: "2026-12-03T11:32:47+00:00", delay: 6},
		{name: "ride days away", legs: []TokenLeg{ride(72 * time.Hour)}},
		{name: "no ride at all", legs: []TokenLeg{walk}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checker, backend := testChecker(t, "", now)
			got, err := checker.CheckRoute(t.Context(), RouteToken{Depart: tc.legs[0].Start, Legs: tc.legs})
			if err != nil {
				t.Fatalf("CheckRoute: %v", err)
			}
			first := ""
			if len(got.NextDepartures) > 0 {
				first = got.NextDepartures[0].Expected
			}
			if first != tc.first || got.DelayMin != tc.delay {
				t.Errorf("next departure %q with delay_min %d, want %q and %d", first, got.DelayMin, tc.first, tc.delay)
			}
			if asked := backend.saw("/Arrivals"); asked != (tc.first != "") {
				t.Errorf("arrivals feed asked = %v, want %v", asked, tc.first != "")
			}
		})
	}
}

// The answer uses the spec's field names and London time throughout.
func TestCheckRouteAnswerShape(t *testing.T) {
	now := time.Date(2026, time.December, 3, 11, 0, 0, 0, time.UTC)
	checker, _ := testChecker(t, "", now)
	res, err := checker.CheckRoute(t.Context(), RouteToken{Depart: now, Legs: []TokenLeg{{
		Mode: "tube", Line: "northern", Direction: "Inbound", From: "940GZZLUKSX", To: "940GZZLULNB",
		Stops: []string{"940GZZLUKSX", "940GZZLUCHX", "940GZZLULNB"},
		Start: now, End: now.Add(20 * time.Minute),
	}}})
	if err != nil {
		t.Fatalf("CheckRoute: %v", err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, field := range []string{
		"status", "new_issues", "ongoing_issues", "delay_min", "next_departures",
		"suggest_replan", "retrieved_at", "valid_for_minutes", "confidence",
	} {
		if _, ok := got[field]; !ok {
			t.Errorf("answer %s has no %q field", raw, field)
		}
	}
	if want := "2026-12-03T11:00:00+00:00"; got["retrieved_at"] != want {
		t.Errorf("retrieved_at = %v, want %v", got["retrieved_at"], want)
	}
	issues, _ := got["new_issues"].([]any)
	if len(issues) == 0 {
		t.Fatalf("new_issues is empty, want the northern delay")
	}
	if issue := issues[0].(map[string]any); issue["line"] != "northern" || issue["severity"] == nil || issue["text"] == nil {
		t.Errorf("issue = %v, want line, severity and text", issue)
	}
}

func TestCheckRouteEmptyToken(t *testing.T) {
	checker, _ := testChecker(t, "", time.Now())
	if _, err := checker.CheckRoute(t.Context(), RouteToken{}); err == nil {
		t.Errorf("CheckRoute accepted a token with no legs, want an error")
	}
}
