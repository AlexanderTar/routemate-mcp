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

func roadClient(t *testing.T, name string) *tfl.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(loadFixture(t, name))
	}))
	t.Cleanup(srv.Close)
	return tfl.New("test-key", tfl.WithBaseURL(srv.URL))
}

func mustLegPath(t *testing.T, s string) []issues.LatLon {
	t.Helper()
	path, err := issues.ParseLegPath(s)
	if err != nil {
		t.Fatalf("ParseLegPath: %v", err)
	}
	return path
}

func roadSpan(start, end time.Time) ref.Span {
	return ref.Span{Start: start, End: end}
}

// Road works match bus, cycle and walking polylines within 25 m: points and
// street segments near the path flag the leg, farther ones do not, whatever
// coordinate order each feed uses. Works with recurring schedules apply
// only inside their slots.
func TestJoinRoadWorksTable(t *testing.T) {
	// East-west path at latitude 51.5, about 70 m long. The backend stores
	// road coordinates lon,lat while the leg polyline is lat,lon.
	path := mustLegPath(t, "[[51.50000,-0.12000],[51.50000,-0.11900]]")
	day := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	legAt := func(at time.Time) issues.Leg {
		return issues.Leg{
			Line: "133", Direction: "Inbound",
			Stops: []string{"490011244J"},
			Start: at, End: at.Add(20 * time.Minute),
		}
	}
	span := roadSpan(
		time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC),
	)
	near := issues.RoadDisruption{
		ID: "TIMS-near", Point: issues.LonLat(-0.11950, 51.50005),
		HasPoint: true, Location: "Near Street", Comments: "near works",
		Validity: span,
	}
	far := issues.RoadDisruption{
		ID: "TIMS-far", Point: issues.LonLat(-0.11950, 51.50100),
		HasPoint: true, Location: "Far Street", Comments: "far works",
		Validity: span,
	}
	segNear := issues.RoadDisruption{
		ID: "TIMS-seg-near", Location: "Near Segment", Comments: "near segment",
		Segments: []issues.RoadSegment{{
			Name:   "Near Segment",
			Closed: true,
			Points: []issues.LatLon{
				issues.LonLat(-0.11960, 51.50002),
				issues.LonLat(-0.11940, 51.49998),
			},
		}},
		Validity: span,
	}
	segFar := issues.RoadDisruption{
		ID: "TIMS-seg-far", Location: "Far Segment", Comments: "far segment",
		Segments: []issues.RoadSegment{{
			Name:   "Far Segment",
			Closed: true,
			Points: []issues.LatLon{
				issues.LonLat(-0.11960, 51.50200),
				issues.LonLat(-0.11940, 51.50200),
			},
		}},
		Validity: span,
	}
	// The top-level window is only the current slot: later slots come from
	// the recurring schedules, so a leg there matches outside the window.
	recurring := issues.RoadDisruption{
		ID: "TIMS-recurring", Point: issues.LonLat(-0.11950, 51.50005),
		HasPoint: true, Location: "Recurring Street", Comments: "night works",
		Validity: roadSpan(
			time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC),
			time.Date(2026, 12, 4, 23, 59, 0, 0, time.UTC),
		),
		Recurring: []ref.Span{roadSpan(
			time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC),
			time.Date(2026, 12, 5, 23, 59, 0, 0, time.UTC),
		)},
	}
	// About 20 m north of the path matches the 25 m rule; about 30 m
	// north does not.
	edgeNear := issues.RoadDisruption{
		ID: "TIMS-edge-near", Point: issues.LonLat(-0.11950, 51.50018),
		HasPoint: true, Location: "Edge Near Street", Comments: "edge works",
		Validity: span,
	}
	edgeFar := issues.RoadDisruption{
		ID: "TIMS-edge-far", Point: issues.LonLat(-0.11950, 51.50027),
		HasPoint: true, Location: "Edge Far Street", Comments: "far edge works",
		Validity: span,
	}
	for _, tc := range []struct {
		name       string
		leg        issues.Leg
		disruption issues.RoadDisruption
		want       int
		validity   *ref.Span
	}{
		{"point within 25 m flags the leg", legAt(day), near, 1, nil},
		{"point beyond 25 m does not", legAt(day), far, 0, nil},
		{"point about 20 m away matches", legAt(day), edgeNear, 1, nil},
		{"point about 30 m away does not", legAt(day), edgeFar, 0, nil},
		{"closed segment within 25 m flags the leg", legAt(day), segNear, 1, nil},
		{"closed segment beyond 25 m does not", legAt(day), segFar, 0, nil},
		{
			"recurring works in the top-level window flag the leg",
			legAt(day), recurring, 1, nil,
		},
		{
			"recurring works in a later slot flag the leg outside the window",
			legAt(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)), recurring, 1, &recurring.Recurring[0],
		},
		{
			"recurring works outside every slot do not",
			legAt(time.Date(2026, 12, 5, 3, 0, 0, 0, time.UTC)), recurring, 0, nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := issues.JoinRoadWorks(tc.leg, path, []issues.RoadDisruption{tc.disruption})
			if len(got) != tc.want {
				t.Errorf("JoinRoadWorks = %d issues, want %d", len(got), tc.want)
			}
			for _, issue := range got {
				if issue.Kind != issues.KindRoadWorks {
					t.Errorf("JoinRoadWorks kind = %q, want road_works", issue.Kind)
				}
			}
			if tc.validity != nil {
				if len(got) != 1 {
					t.Fatalf("JoinRoadWorks = %d issues, want 1 to check the validity", len(got))
				}
				if got[0].Validity != *tc.validity {
					t.Errorf("JoinRoadWorks validity = %v, want the matching slot %v", got[0].Validity, *tc.validity)
				}
			}
		})
	}
}

// A disruption in backend lon,lat order joins a leg polyline in lat,lon
// order: the same street corner in each feed's own order must meet. The
// point sits far from the path, so only the closed street segment can
// match: parsing the line string in leg order would move it away and lose
// the issue, and the issue carries the street's name.
func TestJoinRoadWorksCoordinateOrders(t *testing.T) {
	path := mustLegPath(t, "[[51.50000,-0.12000],[51.50000,-0.11900]]")
	leg := issues.Leg{
		Line: "133", Direction: "Inbound",
		Stops: []string{"490011244J"},
		Start: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 12, 4, 10, 20, 0, 0, time.UTC),
	}
	body := `[{"id":"TIMS-order","point":"[-0.09800,51.60000]","comments":"corner works",` +
		`"location":"Corner","startDateTime":"2026-12-03T00:00:00Z","endDateTime":"2026-12-05T00:00:00Z",` +
		`"streets":[{"name":"Order Street","closure":"Closed",` +
		`"segments":[{"lineString":"[[-0.11960,51.50002],[-0.11940,51.49998]]"}]}]}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL))
	disruptions, err := issues.FetchRoadDisruptions(t.Context(), client)
	if err != nil {
		t.Fatalf("FetchRoadDisruptions: %v", err)
	}
	got := issues.JoinRoadWorks(leg, path, disruptions)
	if len(got) != 1 {
		t.Fatalf("JoinRoadWorks across coordinate orders = %d issues, want 1", len(got))
	}
	if got[0].Place != "Order Street" {
		t.Errorf("JoinRoadWorks place = %q, want the closed segment's street", got[0].Place)
	}
}

// A one-point path still matches a segment within 25 m: the leg point
// sits just outside the segment's own tight box but inside the widened
// one, about 7 m from the segment's end.
func TestJoinRoadWorksSinglePointPath(t *testing.T) {
	path := mustLegPath(t, "[[51.50010,-0.11940]]")
	leg := issues.Leg{
		Line: "133", Direction: "Inbound",
		Stops: []string{"490011244J"},
		Start: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 12, 4, 10, 20, 0, 0, time.UTC),
	}
	disruption := issues.RoadDisruption{
		ID: "TIMS-single", Location: "Single Street", Comments: "single works",
		Segments: []issues.RoadSegment{{
			Name:   "Single Street",
			Closed: true,
			Points: []issues.LatLon{
				issues.LonLat(-0.12000, 51.50010),
				issues.LonLat(-0.11950, 51.50010),
			},
		}},
		Validity: roadSpan(
			time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC),
		),
	}
	if got := issues.JoinRoadWorks(leg, path, []issues.RoadDisruption{disruption}); len(got) != 1 {
		t.Errorf("JoinRoadWorks single-point path = %d issues, want 1", len(got))
	}
}

// The recorded daily event applies in every day's slot, not just the
// top-level window: TIMS-237462 runs 9:00-23:59 daily, so a leg tomorrow
// midday on its point flags, while a leg at 03:00 does not.
func TestJoinRoadWorksRecurringFixture(t *testing.T) {
	got, err := issues.FetchRoadDisruptions(t.Context(), roadClient(t, "road_disruption_all.trimmed.json"))
	if err != nil {
		t.Fatalf("FetchRoadDisruptions: %v", err)
	}
	var single []issues.RoadDisruption
	for _, disruption := range got {
		if disruption.ID == "TIMS-237462" {
			single = append(single, disruption)
		}
	}
	if len(single) != 1 {
		t.Fatalf("recorded feed holds %d TIMS-237462 entries, want 1", len(single))
	}
	// East-west path through the recorded point (-0.15332, 51.504823).
	path := mustLegPath(t, "[[51.504823,-0.154320],[51.504823,-0.152320]]")
	at := func(day, hour int) issues.Leg {
		start := time.Date(2026, 12, day, hour, 0, 0, 0, time.UTC)
		return issues.Leg{
			Line: "11", Direction: "Inbound",
			Stops: []string{"490011244J"},
			Start: start, End: start.Add(20 * time.Minute),
		}
	}
	if got := issues.JoinRoadWorks(at(4, 12), path, single); len(got) != 1 {
		t.Errorf("JoinRoadWorks tomorrow in the slot = %d issues, want 1", len(got))
	}
	if got := issues.JoinRoadWorks(at(3, 12), path, single); len(got) != 1 {
		t.Errorf("JoinRoadWorks today in the window = %d issues, want 1", len(got))
	}
	if got := issues.JoinRoadWorks(at(4, 3), path, single); len(got) != 0 {
		t.Errorf("JoinRoadWorks tomorrow outside the slot = %d issues, want 0", len(got))
	}
}

// The recorded road feed parses: every entry keeps its id and a sane
// window, and the streets carry their own closure flag.
func TestFetchRoadDisruptionsFixtures(t *testing.T) {
	got, err := issues.FetchRoadDisruptions(t.Context(), roadClient(t, "road_disruption_all.trimmed.json"))
	if err != nil {
		t.Fatalf("FetchRoadDisruptions: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("FetchRoadDisruptions found no disruptions in the fixture")
	}
	closed := 0
	for _, disruption := range got {
		if disruption.ID == "" {
			t.Error("FetchRoadDisruptions returned a disruption with no id")
		}
		if !disruption.Validity.End.After(disruption.Validity.Start) {
			t.Errorf("disruption %s has a backwards window", disruption.ID)
		}
		for _, seg := range disruption.Segments {
			if seg.Closed {
				closed++
			}
		}
	}
	if closed == 0 {
		t.Error("FetchRoadDisruptions lost the streets closure flags")
	}
}
