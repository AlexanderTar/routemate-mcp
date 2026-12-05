package issues_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

func stationClient(t *testing.T, name string) *tfl.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(loadFixture(t, name))
	}))
	t.Cleanup(srv.Close)
	return tfl.New("test-key", tfl.WithBaseURL(srv.URL))
}

// Role-weighted station issues: boarding, alighting and interchange
// stations weigh fully; stations only passed through raise only closures
// that stop trains calling. Windows come from the shared validity rule.
func TestJoinStationTable(t *testing.T) {
	disruptions, err := issues.FetchStationDisruptions(t.Context(), stationClient(t, "stop_disr_rail.json"), []string{"940GZZLUBWT", "940GZZLUPCO"})
	if err != nil {
		t.Fatalf("FetchStationDisruptions: %v", err)
	}
	if len(disruptions) == 0 {
		t.Fatal("FetchStationDisruptions found no disruptions in the fixture")
	}
	inside := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	outside := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	leg := func(stops []string, at time.Time) issues.Leg {
		return issues.Leg{
			Line:      "central",
			Direction: "Inbound",
			Stops:     stops,
			Start:     at,
			End:       at.Add(20 * time.Minute),
		}
	}
	for _, tc := range []struct {
		name         string
		leg          issues.Leg
		interchange  []string
		want         int
		wantSeverity issues.Severity
	}{
		{
			"closure at the boarding stop inside the window flags the leg",
			leg([]string{"940GZZLUBWT", "940GZZLUXXX"}, inside), nil, 1, issues.SeverityBlocking,
		},
		{
			"closure inside the window but outside the leg time does not flag",
			leg([]string{"940GZZLUBWT", "940GZZLUXXX"}, outside), nil, 0, "",
		},
		{
			"notice at a station only passed through does not flag",
			leg([]string{"940GZZLUAAA", "940GZZLUPCO", "940GZZLUBBB"}, inside), nil, 0, "",
		},
		{
			"closure at a station only passed through still flags",
			leg([]string{"940GZZLUAAA", "940GZZLUBWT", "940GZZLUBBB"}, inside), nil, 1, issues.SeverityBlocking,
		},
		{
			"notice at an interchange station flags",
			leg([]string{"940GZZLUAAA", "940GZZLUPCO", "940GZZLUBBB"}, inside), []string{"940GZZLUPCO"}, 1, issues.SeverityMinor,
		},
		{
			"part closure naming another line does not flag a pass-through leg",
			issues.Leg{
				Line: "metropolitan", Direction: "Inbound",
				Stops: []string{"940GZZLUAAA", "940GZZLURYL", "940GZZLUBBB"},
				Start: inside, End: inside.Add(20 * time.Minute),
			}, nil, 0, "",
		},
		{
			"part closure naming the leg's line still flags a pass-through leg",
			issues.Leg{
				Line: "piccadilly", Direction: "Inbound",
				Stops: []string{"940GZZLUAAA", "940GZZLURYL", "940GZZLUBBB"},
				Start: inside, End: inside.Add(20 * time.Minute),
			}, nil, 1, issues.SeverityMajor,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := issues.JoinStationIssues(tc.leg, disruptions, tc.interchange)
			if len(got) != tc.want {
				t.Errorf("JoinStationIssues = %d issues, want %d", len(got), tc.want)
			}
			for _, issue := range got {
				if issue.Kind != issues.KindStationClosure {
					t.Errorf("JoinStationIssues kind = %q, want station_closure", issue.Kind)
				}
			}
			if tc.wantSeverity != "" {
				if len(got) == 0 {
					t.Errorf("JoinStationIssues has no issue to check severity %q on", tc.wantSeverity)
				} else if got[0].Severity != tc.wantSeverity {
					t.Errorf("JoinStationIssues severity = %q, want %q", got[0].Severity, tc.wantSeverity)
				}
			}
		})
	}
}
