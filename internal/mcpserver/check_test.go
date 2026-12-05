package mcpserver

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// northernSuspended is a whole-line suspension with no affected sections.
const northernSuspended = `[{"id":"northern","lineStatuses":[{"statusSeverity":2,"statusSeverityDescription":"Suspended","reason":"Northern line: suspended.","validityPeriods":[{"fromDate":"2026-12-03T04:00:00Z","toDate":"2026-12-04T01:29:00Z"}]}]}]`

func TestCheckRouteByToken(t *testing.T) {
	backend := newBackend(t)
	client := connect(t, testServer(t, backend))
	planned := answered(t, client, "plan_journey", trip(nil))
	token := objects(planned["options"])[0]["route_token"]

	got := answered(t, client, "check_route", map[string]any{"route_token": token})
	if got["status"] != "ok" || got["suggest_replan"] != false {
		t.Errorf("unchanged route = %v / %v, want ok and no replan", got["status"], got["suggest_replan"])
	}
	if got["confidence"] != "live" {
		t.Errorf("confidence = %v, want live", got["confidence"])
	}
	departures := objects(got["next_departures"])
	if len(departures) == 0 || departures[0]["line"] != "northern" {
		t.Errorf("next_departures = %v, want northern trains for the first leg", departures)
	}
}

func TestCheckRouteReportsNewSuspension(t *testing.T) {
	backend := newBackend(t)
	client := connect(t, testServer(t, backend))
	planned := answered(t, client, "plan_journey", trip(nil))
	token := objects(planned["options"])[0]["route_token"]

	backend.setStatus(northernSuspended)
	got := answered(t, client, "check_route", map[string]any{"route_token": token})
	if got["status"] != "blocked" || got["suggest_replan"] != true {
		t.Errorf("status = %v, replan = %v, want blocked and replan", got["status"], got["suggest_replan"])
	}
	if issues := objects(got["new_issues"]); len(issues) == 0 || issues[0]["line"] != "northern" {
		t.Errorf("new_issues = %v, want the northern suspension", issues)
	}
}

// depart_at moves the whole trip: a week on it is checked against planned
// works, and today's trains say nothing about it.
func TestCheckRouteMovesToANewDepartureTime(t *testing.T) {
	backend := newBackend(t)
	client := connect(t, testServer(t, backend))
	planned := answered(t, client, "plan_journey", trip(nil))
	token := objects(planned["options"])[0]["route_token"]

	got := answered(t, client, "check_route", map[string]any{"route_token": token, "depart_at": "2026-12-10T09:00"})
	if got["confidence"] != "planned" {
		t.Errorf("confidence = %v, want planned", got["confidence"])
	}
	if departures := objects(got["next_departures"]); len(departures) != 0 {
		t.Errorf("next_departures = %v, want none a week ahead", departures)
	}
	if !backend.saw("/Status/2026-12-10T09:00") {
		t.Errorf("status was not fetched for the new time")
	}
}

// Explicit legs carry no stop list, so every issue on the line is shown.
// A section closure blocks an explicit leg whose from and to straddle it
// or name it, and only degrades when both ends lie outside the section;
// a whole-line issue blocks.
func TestCheckRouteByLegs(t *testing.T) {
	sunday := time.Date(2026, time.December, 6, 10, 0, 0, 0, time.UTC)
	bakerloo := map[string]any{"mode": "tube", "line": "Bakerloo", "start": "2026-12-06T11:30", "end": "2026-12-06T12:00"}
	for _, tc := range []struct {
		name        string
		now         time.Time
		statusFile  string
		statusBody  string
		stationData bool
		leg         map[string]any
		status      string
		confidence  string
		issues      bool
		rail        bool
		replan      bool
	}{
		{
			name: "section closure blocks an explicit leg", now: sunday, statusFile: "line_status_range_weekend_detail.trimmed.json",
			leg: bakerloo, status: "blocked", confidence: "planned", issues: true, replan: true,
		},
		{
			name: "section closure outside the leg only degrades", now: sunday, statusFile: "line_status_range_weekend_detail.trimmed.json",
			leg:    map[string]any{"mode": "tube", "line": "bakerloo", "from": "940GZZLUEAC", "to": "940GZZLUBST", "start": "2026-12-06T11:30", "end": "2026-12-06T12:00"},
			status: "degraded", confidence: "planned", issues: true, replan: false,
		},
		{
			name: "closure between from and to blocks the leg", now: sunday, statusBody: `[{"id":"bakerloo","lineStatuses":[{"statusSeverity":5,"statusSeverityDescription":"Part Closure","reason":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","disruption":{"category":"PlannedWork","categoryDescription":"PlannedWork","description":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","affectedRoutes":[{"direction":"outbound","isEntireRouteSection":false,"routeSectionNaptanEntrySequence":[{"stopPoint":{"naptanId":"940GZZLUWJN"}},{"stopPoint":{"naptanId":"940GZZLUHSN"}}]}]}}]}]`,
			leg:    map[string]any{"mode": "tube", "line": "bakerloo", "from": "940GZZLUQPS", "to": "940GZZLUSGP", "start": "2026-12-06T11:30", "end": "2026-12-06T12:00"},
			status: "blocked", confidence: "planned", issues: true, replan: true,
		},
		{
			name: "closure on the other branch only degrades", now: sunday, statusBody: `[{"id":"central","lineStatuses":[{"statusSeverity":5,"statusSeverityDescription":"Part Closure","reason":"CENTRAL LINE: part closure.","disruption":{"category":"PlannedWork","categoryDescription":"PlannedWork","description":"CENTRAL LINE: part closure.","affectedRoutes":[{"direction":"outbound","isEntireRouteSection":false,"routeSectionNaptanEntrySequence":[{"stopPoint":{"naptanId":"940GZZLUCB4"}}]}]}}]}]`,
			leg:    map[string]any{"mode": "tube", "line": "central", "from": "940GZZLUCB5", "to": "940GZZLUCB3", "start": "2026-12-06T11:30", "end": "2026-12-06T12:00"},
			status: "degraded", confidence: "planned", issues: true, replan: false,
		},
		{
			name: "closure between from and to on the same branch blocks", now: sunday, statusBody: `[{"id":"central","lineStatuses":[{"statusSeverity":5,"statusSeverityDescription":"Part Closure","reason":"CENTRAL LINE: part closure.","disruption":{"category":"PlannedWork","categoryDescription":"PlannedWork","description":"CENTRAL LINE: part closure.","affectedRoutes":[{"direction":"outbound","isEntireRouteSection":false,"routeSectionNaptanEntrySequence":[{"stopPoint":{"naptanId":"940GZZLUCB2"}},{"stopPoint":{"naptanId":"940GZZLUCB3"}}]}]}}]}]`,
			leg:    map[string]any{"mode": "tube", "line": "central", "from": "940GZZLUCB1", "to": "940GZZLUCB4", "start": "2026-12-06T11:30", "end": "2026-12-06T12:00"},
			status: "blocked", confidence: "planned", issues: true, replan: true,
		},
		{
			name: "other direction is spared", now: sunday, statusBody: `[{"id":"bakerloo","lineStatuses":[{"statusSeverity":6,"reason":"Southbound severe delays.","disruption":{"affectedRoutes":[{"direction":"inbound"}]}}]}]`,
			leg:    map[string]any{"mode": "tube", "line": "bakerloo", "direction": "outbound", "start": "2026-12-06T11:30"},
			status: "ok", confidence: "planned",
		},
		{
			name: "closure blocks a leg named by station names", now: sunday, stationData: true, statusBody: `[{"id":"bakerloo","lineStatuses":[{"statusSeverity":5,"statusSeverityDescription":"Part Closure","reason":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","disruption":{"category":"PlannedWork","categoryDescription":"PlannedWork","description":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","affectedRoutes":[{"direction":"outbound","isEntireRouteSection":false,"routeSectionNaptanEntrySequence":[{"stopPoint":{"naptanId":"940GZZLUWJN"}},{"stopPoint":{"naptanId":"940GZZLUHSN"}}]}]}}]}]`,
			leg:    map[string]any{"mode": "tube", "line": "bakerloo", "from": "Queen's Park", "to": "Stonebridge Park", "start": "2026-12-06T11:30", "end": "2026-12-06T12:00"},
			status: "blocked", confidence: "planned", issues: true, replan: true,
		},
		{
			name: "closure blocks a leg named by hub ids", now: sunday, stationData: true, statusBody: `[{"id":"bakerloo","lineStatuses":[{"statusSeverity":5,"statusSeverityDescription":"Part Closure","reason":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","disruption":{"category":"PlannedWork","categoryDescription":"PlannedWork","description":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","affectedRoutes":[{"direction":"outbound","isEntireRouteSection":false,"routeSectionNaptanEntrySequence":[{"stopPoint":{"naptanId":"940GZZLUWJN"}},{"stopPoint":{"naptanId":"940GZZLUHSN"}}]}]}}]}]`,
			leg:    map[string]any{"mode": "tube", "line": "bakerloo", "from": "HUBQPW", "to": "HUBSBP", "start": "2026-12-06T11:30", "end": "2026-12-06T12:00"},
			status: "blocked", confidence: "planned", issues: true, replan: true,
		},
		{
			name: "closure blocks a leg with only one end", now: sunday, stationData: true, statusBody: `[{"id":"bakerloo","lineStatuses":[{"statusSeverity":5,"statusSeverityDescription":"Part Closure","reason":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","disruption":{"category":"PlannedWork","categoryDescription":"PlannedWork","description":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","affectedRoutes":[{"direction":"outbound","isEntireRouteSection":false,"routeSectionNaptanEntrySequence":[{"stopPoint":{"naptanId":"940GZZLUWJN"}},{"stopPoint":{"naptanId":"940GZZLUHSN"}}]}]}}]}]`,
			leg:    map[string]any{"mode": "tube", "line": "bakerloo", "from": "940GZZLUQPS", "start": "2026-12-06T11:30", "end": "2026-12-06T12:00"},
			status: "blocked", confidence: "planned", issues: true, replan: true,
		},
		{
			name: "hub ids outside the closure only degrade", now: sunday, stationData: true, statusBody: `[{"id":"bakerloo","lineStatuses":[{"statusSeverity":5,"statusSeverityDescription":"Part Closure","reason":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","disruption":{"category":"PlannedWork","categoryDescription":"PlannedWork","description":"BAKERLOO LINE: part closure between Willesden Junction and Harlesden.","affectedRoutes":[{"direction":"outbound","isEntireRouteSection":false,"routeSectionNaptanEntrySequence":[{"stopPoint":{"naptanId":"940GZZLUWJN"}},{"stopPoint":{"naptanId":"940GZZLUHSN"}}]}]}}]}]`,
			leg:    map[string]any{"mode": "tube", "line": "bakerloo", "from": "HUBEPH", "to": "HUBQPW", "start": "2026-12-06T11:30", "end": "2026-12-06T12:00"},
			status: "degraded", confidence: "planned", issues: true, replan: false,
		},
		{
			name: "whole line suspension blocks", now: testNow, statusBody: northernSuspended,
			leg: map[string]any{"mode": "tube", "line": "northern"}, status: "blocked", confidence: "live", issues: true, replan: true,
		},
		{
			name: "good service", now: testNow, statusBody: `[]`,
			leg: map[string]any{"mode": "national-rail", "line": "thameslink"}, status: "ok", confidence: "live", rail: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newBackend(t)
			backend.status, backend.statusBody = tc.statusFile, tc.statusBody
			backend.stationData = tc.stationData
			client := connect(t, testServerAt(t, backend, tc.now))
			got := answered(t, client, "check_route", map[string]any{"legs": []any{tc.leg}})
			if got["status"] != tc.status {
				t.Errorf("status = %v, want %s: %v", got["status"], tc.status, got)
			}
			if replan, _ := got["suggest_replan"].(bool); replan != tc.replan {
				t.Errorf("suggest_replan = %v, want %v", replan, tc.replan)
			}
			if got["confidence"] != tc.confidence {
				t.Errorf("confidence = %v, want %s", got["confidence"], tc.confidence)
			}
			if found := len(objects(got["new_issues"])) > 0; found != tc.issues {
				t.Errorf("new_issues = %v, want some = %v", got["new_issues"], tc.issues)
			}
			credit, _ := got["attribution"].(string)
			if has := strings.HasSuffix(credit, nationalRailCredit); has != tc.rail {
				t.Errorf("National Rail credit present = %v, want %v", has, tc.rail)
			}
			// National Rail status is unknown unless the backend reports it.
			unknown, _ := got["status_unknown_lines"].([]any)
			if has := slices.Contains(unknown, any("thameslink")); has != tc.rail {
				t.Errorf("status_unknown_lines = %v", unknown)
			}
		})
	}
}

// Route ids live only in server memory: a restart loses them, so
// check_route with an old id fails and points at planning again.
func TestCheckRouteLostOnRestart(t *testing.T) {
	serve := func(backend *fakeBackend) *mcp.ClientSession {
		t.Helper()
		client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}))
		return connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: func() time.Time { return testNow }}))
	}
	planned := answered(t, serve(newBackend(t)), "plan_journey", trip(nil))
	token, _ := objects(planned["options"])[0]["route_token"].(string)
	if len(token) > 64 {
		t.Errorf("route_token is %d characters, want a short id to copy", len(token))
	}
	got := call(t, serve(newBackend(t)), "check_route", map[string]any{"route_token": token})
	if !got.isError {
		t.Fatalf("re-check after a restart succeeded, want an unknown-id error")
	}
	if !strings.Contains(got.text, "plan") {
		t.Errorf("error %q does not point at planning again", got.text)
	}
}

func TestCheckRouteErrorsSayHowToFix(t *testing.T) {
	leg := map[string]any{"mode": "tube", "line": "northern"}
	for _, tc := range []struct {
		name string
		args map[string]any
		fail []string
		want []string
	}{
		{name: "nothing to check", args: map[string]any{}, want: []string{"route_token", "legs"}},
		{name: "token and legs", args: map[string]any{"route_token": "v2.a.b", "legs": []any{leg}}, want: []string{"either"}},
		{name: "damaged token", args: map[string]any{"route_token": "v2.aaaa.bbbb"}, want: []string{"legs"}},
		{name: "old token version", args: map[string]any{"route_token": "v1.aaaa.bbbb"}, want: []string{"legs"}},
		{name: "walking only", args: map[string]any{"legs": []any{map[string]any{"mode": "walking"}}}, want: []string{"line"}},
		{name: "bad leg time", args: map[string]any{"legs": []any{map[string]any{"mode": "tube", "line": "northern", "start": "noon"}}}, want: []string{"ISO 8601"}},
		{name: "bad depart_at", args: map[string]any{"legs": []any{leg}, "depart_at": "noon"}, want: []string{"depart_at", "ISO 8601"}},
		{name: "backend down", args: map[string]any{"legs": []any{leg}}, fail: []string{"/Status"}, want: []string{"retry"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newBackend(t)
			backend.fail = tc.fail
			got := call(t, connect(t, testServer(t, backend)), "check_route", tc.args)
			if !got.isError {
				t.Fatalf("answered %s, want an error", got.text)
			}
			for _, want := range tc.want {
				if !strings.Contains(got.text, want) {
					t.Errorf("error %q does not mention %q", got.text, want)
				}
			}
			if strings.Contains(got.text, "/Line/") {
				t.Errorf("error %q exposes the backend request", got.text)
			}
		})
	}
}
