package issues_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate testdata directory")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "testdata", name))
	if err != nil {
		t.Fatalf("loading fixture %s: %v", name, err)
	}
	return raw
}

func span(t *testing.T, from, to string) ref.Span {
	t.Helper()
	s, err := ref.ParseSpan(from, to)
	if err != nil {
		t.Fatalf("ParseSpan: %v", err)
	}
	return s
}

func TestJoinLegTable(t *testing.T) {
	legStart := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	legEnd := time.Date(2026, 12, 6, 10, 30, 0, 0, time.UTC)
	leg := issues.Leg{
		Line:      "bakerloo",
		Direction: "Inbound",
		Stops:     []string{"940GZZLUHAW", "940GZZLUKEN", "940GZZLUQPS"},
		Start:     legStart,
		End:       legEnd,
	}
	inside := issues.LineStatus{
		Line:         "bakerloo",
		Severity:     5,
		SeverityText: "Part Closure",
		Reason:       "No service between Queens Park and Harrow & Wealdstone",
		Category:     "PlannedWork",
		Validity:     []ref.Span{span(t, "2026-12-06T04:30:00Z", "2026-12-07T01:29:00Z")},
		Routes: []issues.AffectedRoute{{
			Direction: "inbound",
			StopIDs:   []string{"940GZZLUHAW", "940GZZLUKEN", "940GZZLUQPS"},
		}},
	}
	outside := issues.LineStatus{
		Line:         "bakerloo",
		Severity:     5,
		SeverityText: "Part Closure",
		Reason:       "No service next weekend",
		Category:     "PlannedWork",
		Validity:     []ref.Span{span(t, "2026-12-13T04:30:00Z", "2026-12-14T01:29:00Z")},
		Routes: []issues.AffectedRoute{{
			Direction: "inbound",
			StopIDs:   []string{"940GZZLUHAW", "940GZZLUKEN", "940GZZLUQPS"},
		}},
	}
	for _, tc := range []struct {
		name     string
		statuses []issues.LineStatus
		want     int
	}{
		{"works inside the window flags the leg", []issues.LineStatus{inside}, 1},
		{"works outside the window does not", []issues.LineStatus{outside}, 0},
		{"good service is no issue", []issues.LineStatus{{
			Line: "bakerloo", Severity: 10, SeverityText: "Good Service",
		}}, 0},
		{"another line is no issue", []issues.LineStatus{{
			Line: "central", Severity: 6, SeverityText: "Severe Delays",
			Validity: []ref.Span{span(t, "2026-12-06T04:30:00Z", "2026-12-07T01:29:00Z")},
		}}, 0},
		{"opposite direction is no issue", []issues.LineStatus{{
			Line: "bakerloo", Severity: 5, SeverityText: "Part Closure",
			Validity: []ref.Span{span(t, "2026-12-06T04:30:00Z", "2026-12-07T01:29:00Z")},
			Routes: []issues.AffectedRoute{{
				Direction: "outbound",
				StopIDs:   []string{"940GZZLUHAW", "940GZZLUKEN"},
			}},
		}}, 0},
		{"no shared stops is no issue", []issues.LineStatus{{
			Line: "bakerloo", Severity: 5, SeverityText: "Part Closure",
			Validity: []ref.Span{span(t, "2026-12-06T04:30:00Z", "2026-12-07T01:29:00Z")},
			Routes: []issues.AffectedRoute{{
				Direction: "inbound",
				StopIDs:   []string{"940GZZLUECT", "940GZZLUWLO"},
			}},
		}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := issues.JoinLeg(leg, tc.statuses); len(got) != tc.want {
				t.Errorf("JoinLeg = %d issues, want %d", len(got), tc.want)
			}
		})
	}
}

// TestJoinLegFixtures serves recorded backend payloads and checks the join
// end to end: the northern delay flags a leg through its section, and the
// weekend works flag a leg on the closed section. Only severities, kinds
// and counts are asserted, never the backend's wording.
func TestJoinLegFixtures(t *testing.T) {
	northern := loadFixture(t, "line_status_northern_detail.json")
	weekend := loadFixture(t, "line_status_range_weekend_detail.trimmed.json")

	serve := func(t *testing.T, body []byte) *tfl.Client {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(body)
		}))
		t.Cleanup(srv.Close)
		return tfl.New("test-key", tfl.WithBaseURL(srv.URL))
	}

	t.Run("live delay flags a leg through the section", func(t *testing.T) {
		statuses, err := issues.FetchNow(t.Context(), serve(t, northern), []string{"northern"})
		if err != nil {
			t.Fatalf("FetchNow: %v", err)
		}
		leg := issues.Leg{
			Line:      "northern",
			Direction: "Inbound",
			Stops:     []string{"940GZZLUCTN", "940GZZLUMTC"},
			Start:     time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC),
			End:       time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		}
		got := issues.JoinLeg(leg, statuses)
		if len(got) == 0 {
			t.Fatalf("JoinLeg found no issue on a delayed section")
		}
		for _, issue := range got {
			if issue.Severity != issues.SeverityMinor {
				t.Errorf("JoinLeg severity = %q, want minor", issue.Severity)
			}
			if issue.Kind != issues.KindLineStatus {
				t.Errorf("JoinLeg kind = %q, want line_status", issue.Kind)
			}
			if issue.Text == "" || issue.Line == "" {
				t.Errorf("JoinLeg dropped the backend text or line: %+v", issue)
			}
		}
	})

	t.Run("weekend closure flags a leg on the closed section", func(t *testing.T) {
		start := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
		end := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
		statuses, err := issues.FetchWindow(t.Context(), serve(t, weekend), issues.RailLines, start, end)
		if err != nil {
			t.Fatalf("FetchWindow: %v", err)
		}
		leg := issues.Leg{
			Line:      "bakerloo",
			Direction: "Inbound",
			Stops:     []string{"940GZZLUHAW", "940GZZLUKEN", "940GZZLUQPS"},
			Start:     time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC),
			End:       time.Date(2026, 12, 6, 10, 30, 0, 0, time.UTC),
		}
		got := issues.JoinLeg(leg, statuses)
		if len(got) == 0 {
			t.Fatalf("JoinLeg found no issue on a closed section")
		}
		for _, issue := range got {
			if issue.Severity != issues.SeverityMajor && issue.Severity != issues.SeverityBlocking {
				t.Errorf("JoinLeg severity = %q, want major or blocking", issue.Severity)
			}
			if issue.Kind != issues.KindPlannedWork {
				t.Errorf("JoinLeg kind = %q, want planned_work", issue.Kind)
			}
		}
	})
}

func TestMapSeverityTable(t *testing.T) {
	for _, tc := range []struct {
		sev  int
		want issues.Severity
	}{
		{1, issues.SeverityBlocking},
		{2, issues.SeverityBlocking},
		{4, issues.SeverityBlocking},
		{16, issues.SeverityBlocking},
		{20, issues.SeverityBlocking},
		{0, issues.SeverityMajor},
		{3, issues.SeverityMajor},
		{5, issues.SeverityMajor},
		{6, issues.SeverityMajor},
		{8, issues.SeverityMajor},
		{11, issues.SeverityMajor},
		{15, issues.SeverityMajor},
		{7, issues.SeverityMinor},
		{9, issues.SeverityMinor},
		{12, issues.SeverityMinor},
		{14, issues.SeverityMinor},
		{17, issues.SeverityMinor},
		{10, issues.SeverityInfo},
		{13, issues.SeverityInfo},
		{18, issues.SeverityInfo},
		{19, issues.SeverityInfo},
		{99, issues.SeverityInfo},
	} {
		if got := issues.MapSeverity(tc.sev); got != tc.want {
			t.Errorf("MapSeverity(%d) = %q, want %q", tc.sev, got, tc.want)
		}
	}
}

func TestJoinLegSetsPlace(t *testing.T) {
	legStart := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	legEnd := time.Date(2026, 12, 6, 10, 30, 0, 0, time.UTC)
	leg := issues.Leg{
		Line:      "bakerloo",
		Direction: "Inbound",
		Stops:     []string{"940GZZLUHAW", "940GZZLUKEN", "940GZZLUQPS"},
		Start:     legStart,
		End:       legEnd,
	}
	status := issues.LineStatus{
		Line:         "bakerloo",
		Severity:     5,
		SeverityText: "Part Closure",
		Reason:       "No service between Queens Park and Harrow & Wealdstone",
		Category:     "PlannedWork",
		Validity:     []ref.Span{span(t, "2026-12-06T04:30:00Z", "2026-12-07T01:29:00Z")},
		Routes: []issues.AffectedRoute{{
			Direction: "inbound",
			StopIDs:   []string{"940GZZLUHAW", "940GZZLUKEN", "940GZZLUQPS"},
		}},
	}
	got := issues.JoinLeg(leg, []issues.LineStatus{status})
	if len(got) != 1 {
		t.Fatalf("JoinLeg = %d issues, want 1", len(got))
	}
	if got[0].Place == "" {
		t.Errorf("JoinLeg left Place empty on a sectioned issue")
	}
}
