package issues_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

func busStatusClient(t *testing.T, name string) *tfl.Client {
	t.Helper()
	body := loadFixture(t, name)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return tfl.New("test-key", tfl.WithBaseURL(srv.URL))
}

func TestJoinBusDiversionDirection(t *testing.T) {
	statuses, err := issues.FetchNow(t.Context(), busStatusClient(t, "line_133_status_detail_bus_diversion.json"), []string{"133"})
	if err != nil {
		t.Fatalf("FetchNow: %v", err)
	}
	// The recorded diversion applies towards Streatham only; Procter Street
	// is on its route sequence.
	for _, tc := range []struct {
		name      string
		direction string
		want      int
	}{
		{"same direction flags the leg", "Inbound", 1},
		{"opposite direction is ignored", "Outbound", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leg := issues.Leg{
				Line:      "133",
				Direction: tc.direction,
				Stops:     []string{"490011244J"},
				Start:     time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC),
				End:       time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			}
			got := issues.JoinBusDiversion(leg, statuses)
			if len(got) != tc.want {
				t.Errorf("JoinBusDiversion = %d issues, want %d", len(got), tc.want)
			}
			for _, issue := range got {
				if issue.Kind != issues.KindBusDiversion {
					t.Errorf("JoinBusDiversion kind = %q, want bus_diversion", issue.Kind)
				}
				// A diverted bus still runs: the leg is minor unless the
				// traveller boards at a stop the diversion skips, which
				// the validator promotes.
				if issue.Severity != issues.SeverityMinor {
					t.Errorf("JoinBusDiversion severity = %q, want minor", issue.Severity)
				}
			}
		})
	}
}

// Only real diversions become bus diversions: a delay on the same bus line
// keeps the line status kind, even when the direction matches.
func TestJoinBusDiversionKeepsDelaysLineStatus(t *testing.T) {
	at := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	leg := issues.Leg{
		Line:      "133",
		Direction: "Inbound",
		Stops:     []string{"490011244J"},
		Start:     at,
		End:       at.Add(30 * time.Minute),
	}
	delay := issues.LineStatus{
		Line:         "133",
		Severity:     9,
		SeverityText: "Minor Delays",
		Reason:       "Route 133 is running with minor delays.",
		Category:     "RealTime",
		Validity:     []ref.Span{{Start: at.Add(-time.Hour), End: at.Add(time.Hour)}},
		Routes:       []issues.AffectedRoute{{Direction: "Inbound", StopIDs: []string{"490011244J"}}},
	}
	got := issues.JoinBusDiversion(leg, []issues.LineStatus{delay})
	if len(got) != 1 {
		t.Fatalf("JoinBusDiversion = %d issues for a matching delay, want 1", len(got))
	}
	if got[0].Kind != issues.KindLineStatus {
		t.Errorf("JoinBusDiversion kind = %q, want line_status for a delay", got[0].Kind)
	}
}

func TestJoinStopClosures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(loadFixture(t, "stop_disr_bus.trimmed.json"))
	}))
	t.Cleanup(srv.Close)
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL))
	closures, err := issues.FetchBusClosures(t.Context(), client)
	if err != nil {
		t.Fatalf("FetchBusClosures: %v", err)
	}
	if len(closures) == 0 {
		t.Fatal("FetchBusClosures found no closures in the fixture")
	}
	first := closures[0]
	mid := first.Validity.Start.Add(first.Validity.End.Sub(first.Validity.Start) / 2)

	// The pair's children: the closed stop plus a stop on another
	// stretch. Which one the leg serves depends on the direction.
	other := "490000000X"
	childrenOf := map[string][]string{first.Pair: {first.Atco, other}}
	join := func(leg issues.Leg, route []string) []issues.Issue {
		return issues.JoinStopClosures(leg, closures, route, childrenOf)
	}

	t.Run("closed boarding stop flags the leg", func(t *testing.T) {
		leg := issues.Leg{
			Line:      "3",
			Direction: "Outbound",
			Stops:     []string{first.Atco, "490000031S"},
			Start:     mid,
			End:       mid.Add(15 * time.Minute),
		}
		got := join(leg, nil)
		if len(got) == 0 {
			t.Fatalf("JoinStopClosures found no issue at a closed stop")
		}
		for _, issue := range got {
			if issue.Kind != issues.KindBusStopClosure {
				t.Errorf("JoinStopClosures kind = %q, want bus_stop_closure", issue.Kind)
			}
			if issue.Severity != issues.SeverityMajor {
				t.Errorf("JoinStopClosures severity = %q, want major at the boarding stop", issue.Severity)
			}
		}
	})

	t.Run("pair resolves to the stop on the leg's route", func(t *testing.T) {
		leg := issues.Leg{
			Line:      "3",
			Direction: "Outbound",
			Stops:     []string{first.Pair, "490000031S"},
			Start:     mid,
			End:       mid.Add(15 * time.Minute),
		}
		if got := join(leg, []string{first.Atco}); len(got) == 0 {
			t.Errorf("JoinStopClosures found no issue at a closed pair")
		}
		resolved, ok := issues.ResolveStopPair([]string{first.Atco, "490000001X"}, []string{"490000001X", first.Atco})
		if !ok || resolved != "490000001X" {
			t.Errorf("ResolveStopPair = %q, %v; want the first route stop in the pair", resolved, ok)
		}
	})

	t.Run("closure on the other stop of the pair does not flag", func(t *testing.T) {
		// The leg serves the pair through its other stop, so the
		// closure of first.Atco is not on the leg's route.
		leg := issues.Leg{
			Line:      "3",
			Direction: "Outbound",
			Stops:     []string{first.Pair, "490000031S"},
			Start:     mid,
			End:       mid.Add(15 * time.Minute),
		}
		if got := join(leg, []string{other}); len(got) != 0 {
			t.Errorf("JoinStopClosures = %d issues for the other stop of the pair, want 0", len(got))
		}
	})

	t.Run("closure outside the window does not flag", func(t *testing.T) {
		leg := issues.Leg{
			Line:      "3",
			Direction: "Outbound",
			Stops:     []string{first.Atco},
			Start:     first.Validity.End.Add(time.Hour),
			End:       first.Validity.End.Add(2 * time.Hour),
		}
		if got := join(leg, nil); len(got) != 0 {
			t.Errorf("JoinStopClosures = %d issues outside the window, want 0", len(got))
		}
	})

	t.Run("unaffected stops do not flag", func(t *testing.T) {
		leg := issues.Leg{
			Line:      "3",
			Direction: "Outbound",
			Stops:     []string{"490000031S"},
			Start:     mid,
			End:       mid.Add(15 * time.Minute),
		}
		if got := join(leg, nil); len(got) != 0 {
			t.Errorf("JoinStopClosures = %d issues at unaffected stops, want 0", len(got))
		}
	})

	t.Run("unresolvable boarding stop does not promote a passed stop", func(t *testing.T) {
		// The leg boards at a pair whose children miss the route and
		// passes the closed stop: without a known boarding stop the
		// closure stays minor, even though the closed stop resolves
		// first.
		leg := issues.Leg{
			Line:      "3",
			Direction: "Outbound",
			Stops:     []string{"490GXXXX", first.Atco, "490000031S"},
			Start:     mid,
			End:       mid.Add(15 * time.Minute),
		}
		children := map[string][]string{first.Pair: {first.Atco, other}, "490GXXXX": {"490000001X"}}
		got := issues.JoinStopClosures(leg, closures, []string{first.Atco, "490000031S"}, children)
		if len(got) == 0 {
			t.Fatalf("JoinStopClosures found no issue at a closed stop on the route")
		}
		for _, issue := range got {
			if issue.Severity != issues.SeverityMinor {
				t.Errorf("JoinStopClosures severity = %q, want minor without a known boarding stop", issue.Severity)
			}
		}
	})
}

func TestResolveStopPairFixtures(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/Line/133/Route/Sequence/outbound", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(loadFixture(t, "route_seq_133_outbound.trimmed.json"))
	})
	mux.HandleFunc("/StopPoint/490G000549", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(loadFixture(t, "stop_bus_pair_490G000549.json"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL))

	routeStops, err := issues.FetchRouteStops(t.Context(), client, "133", "Outbound")
	if err != nil {
		t.Fatalf("FetchRouteStops: %v", err)
	}
	if len(routeStops) == 0 {
		t.Fatal("FetchRouteStops found no stops in the fixture")
	}
	children, err := issues.FetchPairChildren(t.Context(), client, "490G000549")
	if err != nil {
		t.Fatalf("FetchPairChildren: %v", err)
	}
	if len(children) == 0 {
		t.Fatal("FetchPairChildren found no children in the fixture")
	}
	// The recorded pair sits on the recorded outbound route: the
	// resolution must pick that stop with nothing appended.
	resolved, ok := issues.ResolveStopPair(children, routeStops)
	if !ok || resolved != "490007523E" {
		t.Errorf("ResolveStopPair = %q, %v; want 490007523E", resolved, ok)
	}
	if idx := indexOf(routeStops, "490007523E"); idx != 16 {
		t.Errorf("route stop 490007523E at index %d, want 16 in travel order", idx)
	}
	if _, ok := issues.ResolveStopPair(children, []string{"490000031S"}); ok {
		t.Errorf("ResolveStopPair matched a stop outside the pair")
	}
}

func indexOf(stops []string, want string) int {
	for i, stop := range stops {
		if stop == want {
			return i
		}
	}
	return -1
}

func TestFetchRouteEscapesIDs(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		_, _ = w.Write([]byte(`{"stopPointSequences":[]}`))
	}))
	t.Cleanup(srv.Close)
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL))

	if _, err := issues.FetchRouteStops(t.Context(), client, "a/b", "Outbound"); err != nil {
		t.Fatalf("FetchRouteStops: %v", err)
	}
	if len(paths) != 1 {
		t.Fatalf("FetchRouteStops made %d calls, want 1", len(paths))
	}
	if got := paths[0]; got != "/Line/a%2Fb/Route/Sequence/outbound" {
		t.Errorf("FetchRouteStops path = %q, want the escaped line id", got)
	}

	paths = nil
	if _, err := issues.FetchPairChildren(t.Context(), client, "c d"); err != nil {
		t.Fatalf("FetchPairChildren: %v", err)
	}
	if len(paths) != 1 {
		t.Fatalf("FetchPairChildren made %d calls, want 1", len(paths))
	}
	if got := paths[0]; got != "/StopPoint/c%20d" {
		t.Errorf("FetchPairChildren path = %q, want the escaped pair id", got)
	}
}

func TestJoinBusDiversionFixtureSeverity(t *testing.T) {
	// The recorded 133 diversion spans years; a leg next summer still sits
	// inside its window.
	statuses, err := issues.FetchNow(t.Context(), busStatusClient(t, "line_133_status_detail_bus_diversion.json"), []string{"133"})
	if err != nil {
		t.Fatalf("FetchNow: %v", err)
	}
	leg := issues.Leg{
		Line:      "133",
		Direction: "Inbound",
		Stops:     []string{"490011244J"},
		Start:     time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC),
		End:       time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
	}
	got := issues.JoinBusDiversion(leg, statuses)
	if len(got) == 0 {
		t.Fatal("JoinBusDiversion found no issue on a diverted leg")
	}
	for _, issue := range got {
		if issue.Text == "" || issue.Line == "" {
			t.Errorf("JoinBusDiversion dropped the backend text or line: %+v", issue)
		}
	}
}
