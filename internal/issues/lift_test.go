package issues_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// liftBackend serves the recorded v1 and v2 lift feeds by path.
func liftBackend(t *testing.T) *tfl.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/Disruptions/Lifts/v2") ||
			strings.HasSuffix(r.URL.Path, "/Disruptions/Lifts/v2/"):
			_, _ = w.Write(loadFixture(t, "lifts_v2.json"))
		default:
			_, _ = w.Write(loadFixture(t, "lifts_v1.json"))
		}
	}))
	t.Cleanup(srv.Close)
	return tfl.New("test-key", tfl.WithBaseURL(srv.URL))
}

// canaryHub builds station data grouping the Canary Wharf tube and DLR
// stations under one hub, mirroring the real feed's hub grouping.
func canaryHub(t *testing.T) *ref.StationData {
	t.Helper()
	files := map[string]string{
		"Stations.csv": "UniqueId,Name,FareZones,HubNaptanCode,Wifi,OutsideStationUniqueId,BlueBadgeCarParking,BlueBadgeCarParkSpaces,TaxiRanksOutsideStation,MainBusInterchange,PierInterchange,NationalRailInterchange,AirportInterchange,EmiratesAirLineInterchange\n" +
			"HUBCAW,Canary Wharf,2,HUBCAW,FALSE,,False,,False,False,False,False,False,False\n",
		"Platforms.csv": "UniqueId,StationUniqueId,PlatformNumber,CardinalDirection,PlatformNaptanCode,FriendlyName,IsCustomerFacing,HasServiceInterchange,AccessibleEntranceName,HasStepFreeRouteInformation\n" +
			"HUBCAW-Plat01-EB-jubilee,HUBCAW,1,Eastbound,940GZZLUCYF,Eastbound Platform 1,TRUE,FALSE,,TRUE\n" +
			"HUBCAW-Plat02-DLR,HUBCAW,2,Southbound,940GZZDLRCW,DLR Platform 2,TRUE,FALSE,,TRUE\n",
		"PlatformServices.csv": "PlatformUniqueId,StopAreaNaptanCode,Line,DirectionTowards,MinGap,MaxGap,AverageGap,MinStep,MaxStep,AverageStep,DesignatedLevelAccessPoint,LocationOfLevelAccess,LevelAccessByManualRamp,AdditionalAccessibilityInformation,GroupName\n",
		"Lifts.csv": "StationUniqueId,LiftUniqueId,LiftId,NationalRailUprn,LiftName,FriendlyName,FromAreas,IntermediateAreas,IntermediateAreas2,ToAreas,LimitedCapacityLift,LiftNotes\n" +
			"HUBCAW,HUBCAW-Lift-LU 2,2,,,Lift LU2,HUBCAW-1000038-BookJ-2,,,HUBCAW-1000038-JubiE-5|HUBCAW-1000038-JubiW-8,False,\n",
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := io.WriteString(f, body); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	data, err := ref.ParseStationData(buf.Bytes())
	if err != nil {
		t.Fatalf("ParseStationData: %v", err)
	}
	return data
}

// A lift fault on one line must not flag another line's leg at the same
// station: the recorded Canary Wharf fault names the Jubilee line areas,
// so a Jubilee leg flags it and a DLR leg at the same hub does not. Lifts
// carry no dates, so a trip tomorrow still shows the fault.
func TestJoinLiftNarrowedByLine(t *testing.T) {
	client := liftBackend(t)
	v2, err := issues.FetchLiftOutages(t.Context(), client)
	if err != nil {
		t.Fatalf("FetchLiftOutages: %v", err)
	}
	v1, err := issues.FetchLiftAreaOutages(t.Context(), client)
	if err != nil {
		t.Fatalf("FetchLiftAreaOutages: %v", err)
	}
	outages := append(v2, v1...)
	if len(outages) == 0 {
		t.Fatal("lift fetches found no outages in the fixtures")
	}
	data := canaryHub(t)
	var canary []issues.LiftOutage
	for _, outage := range outages {
		if data.Hub(outage.Station) == "HUBCAW" {
			canary = append(canary, outage)
		}
	}
	if len(canary) == 0 {
		t.Fatal("no recorded outage at the Canary Wharf hub")
	}
	today := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	tomorrow := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	jubilee := issues.Leg{
		Line: "jubilee", Direction: "Eastbound",
		Stops: []string{"940GZZLUCYF"},
		Start: today, End: today.Add(20 * time.Minute),
	}
	dlr := issues.Leg{
		Line: "dlr", Direction: "Southbound",
		Stops: []string{"940GZZDLRCW"},
		Start: today, End: today.Add(20 * time.Minute),
	}
	later := jubilee
	later.Start, later.End = tomorrow, tomorrow.Add(20*time.Minute)

	// The v2 fault and its two v1 area rows describe the same outage, so
	// the Jubilee leg gets exactly one issue, placed at the station's
	// human name rather than a hub or NaPTAN code.
	if got := issues.JoinLiftIssues(jubilee, canary, data, today, nil); len(got) != 1 {
		t.Errorf("JoinLiftIssues = %d issues on the Jubilee leg, want exactly 1 deduplicated fault", len(got))
	} else {
		for _, issue := range got {
			if issue.Kind != issues.KindLiftOutage {
				t.Errorf("JoinLiftIssues kind = %q, want lift_outage", issue.Kind)
			}
		}
		if got[0].Place != "Canary Wharf Underground Station" {
			t.Errorf("JoinLiftIssues place = %q, want the station name", got[0].Place)
		}
	}
	if got := issues.JoinLiftIssues(dlr, canary, data, today, nil); len(got) != 0 {
		t.Errorf("JoinLiftIssues = %d issues on the DLR leg, want 0 for a Jubilee lift fault", len(got))
	}
	if got := issues.JoinLiftIssues(later, canary, data, today, nil); len(got) == 0 {
		t.Error("JoinLiftIssues hid the fault from a later trip, want it shown as of today")
	} else if !strings.Contains(got[0].Text, "2026-12-03") {
		t.Errorf("later-trip lift text carries no as-of date: %q", got[0].Text)
	}
}

// A fault at a station the leg passes through without boarding, alighting
// or changing there must not flag the leg: only the first and last stops
// and named interchanges count, as with station notices.
func TestJoinLiftIgnoresPassThroughStations(t *testing.T) {
	client := liftBackend(t)
	v2, err := issues.FetchLiftOutages(t.Context(), client)
	if err != nil {
		t.Fatalf("FetchLiftOutages: %v", err)
	}
	v1, err := issues.FetchLiftAreaOutages(t.Context(), client)
	if err != nil {
		t.Fatalf("FetchLiftAreaOutages: %v", err)
	}
	outages := append(v2, v1...)
	data := canaryHub(t)
	today := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	through := issues.Leg{
		Line: "jubilee", Direction: "Eastbound",
		Stops: []string{"940GZZLUXXX", "940GZZLUCYF", "940GZZLUYYY"},
		Start: today, End: today.Add(20 * time.Minute),
	}
	if got := issues.JoinLiftIssues(through, outages, data, today, nil); len(got) != 0 {
		t.Errorf("JoinLiftIssues = %d issues at a passed-through station, want 0", len(got))
	}
	if got := issues.JoinLiftIssues(through, outages, data, today, []string{"940GZZLUCYF"}); len(got) != 1 {
		t.Errorf("JoinLiftIssues = %d issues with the fault station as interchange, want 1", len(got))
	}
}
