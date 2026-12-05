package plan

import (
	"net/http"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

func testPlannerWithStatus(t *testing.T, journey, status string) (*Planner, *fakeBackend) {
	t.Helper()
	backend := &fakeBackend{t: t, journey: journey, status: status}
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}))
	planner := NewPlanner(client)
	planner.Now = func() time.Time {
		return time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
	}
	return planner, backend
}

func usesLine(options []Option, line string) bool {
	for _, option := range options {
		for _, leg := range option.Legs {
			if leg.Line == line {
				return true
			}
		}
	}
	return false
}

func TestPlanSilentAvoidanceNotes(t *testing.T) {
	t.Run("closed line absent from options yields an info note", func(t *testing.T) {
		planner, backend := testPlannerWithStatus(t,
			"j_sat_dalston_canadawater.trimmed.json",
			"line_status_range_weekend_detail.trimmed.json")
		got, err := planner.Plan(t.Context(), "910GDALS", "910GCNDAW",
			Preferences{}, Times{DepartAt: "2026-12-05T13:00:00+00:00"}, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if !backend.saw("windrush,") {
			t.Errorf("planner never asked for the windrush line it routed around")
		}
		if len(got.Options) == 0 {
			t.Fatalf("Plan returned no options")
		}
		if usesLine(got.Options, "windrush") {
			t.Fatalf("options use the closed windrush line")
		}
		var noted *issues.Issue
		for i := range got.Notes {
			if got.Notes[i].Line == "windrush" {
				noted = &got.Notes[i]
			}
		}
		if noted == nil {
			t.Fatalf("no note explains the avoided windrush closure: %v", got.Notes)
		}
		if noted.Severity != issues.SeverityInfo || noted.Kind != issues.KindPlannedWork {
			t.Errorf("windrush note = %+v, want info planned work", noted)
		}
		used := map[string]bool{}
		for _, option := range got.Options {
			for _, leg := range option.Legs {
				used[leg.Line] = true
			}
		}
		for _, note := range got.Notes {
			if used[note.Line] {
				t.Errorf("note names %q, a line the options use: %+v", note.Line, note)
			}
		}
	})

	t.Run("no silent closure means no notes", func(t *testing.T) {
		planner, _ := testPlanner(t, "j_kx_cw.json")
		got, err := planner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF",
			Preferences{}, Times{DepartAt: "2026-12-03T11:19:00+00:00"}, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if len(got.Notes) != 0 {
			t.Errorf("thursday plan carries avoidance notes it should not: %v", got.Notes)
		}
	})
}
