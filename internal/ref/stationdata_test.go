package ref_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// fakeClock is a manually advanced tfl.Clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	f.mu.Lock()
	at := f.now.Add(d)
	f.mu.Unlock()
	ch <- at
	return ch
}

func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

// stationZip builds a zip with the real feed's shapes: a hub station with
// two lifts on different lines, a plain station, and level-access rows.
// The extra strings append rows to the matching file so a changed feed can
// carry a new station.
func stationZip(t *testing.T, extraStations, extraPlatforms, extraServices string) []byte {
	t.Helper()
	files := map[string]string{
		"Stations.csv": "UniqueId,Name,FareZones,HubNaptanCode,Wifi,OutsideStationUniqueId,BlueBadgeCarParking,BlueBadgeCarParkSpaces,TaxiRanksOutsideStation,MainBusInterchange,PierInterchange,NationalRailInterchange,AirportInterchange,EmiratesAirLineInterchange\n" +
			"HUBXYZ,Cross Hub,2,HUBXYZ,FALSE,HUBXYZ-Outside,False,,False,False,False,False,False,False\n" +
			"910GABC,Plain Station,3,,TRUE,910GABC-Outside,False,,False,False,False,False,False,False\n" +
			extraStations,
		"Platforms.csv": "UniqueId,StationUniqueId,PlatformNumber,CardinalDirection,PlatformNaptanCode,FriendlyName,IsCustomerFacing,HasServiceInterchange,AccessibleEntranceName,HasStepFreeRouteInformation\n" +
			"HUBXYZ-Plat01-NB-victoria,HUBXYZ,1,Northbound,9400ZZLUXYZ1,Northbound Platform 1,TRUE,FALSE,,TRUE\n" +
			"HUBXYZ-Plat02-SB-victoria,HUBXYZ,2,Southbound,,Southbound Platform 2,TRUE,FALSE,,TRUE\n" +
			"910GABC-Plat01-EB-piccadilly,910GABC,1,Eastbound,9400ZZLGABC1,Eastbound Platform 1,TRUE,FALSE,,TRUE\n" +
			extraPlatforms,
		"PlatformServices.csv": "PlatformUniqueId,StopAreaNaptanCode,Line,DirectionTowards,MinGap,MaxGap,AverageGap,MinStep,MaxStep,AverageStep,DesignatedLevelAccessPoint,LocationOfLevelAccess,LevelAccessByManualRamp,AdditionalAccessibilityInformation,GroupName\n" +
			"HUBXYZ-Plat01-NB-victoria,940GZZLUXYZ,victoria,Brixton,0,85,,0,50,,TRUE,2 centre doors on car 5,False,,\n" +
			"HUBXYZ-Plat02-SB-victoria,940GZZLUXYZ,victoria,High Barnet,0,85,,0,50,,FALSE,,,,\n" +
			"910GABC-Plat01-EB-piccadilly,910GABC,piccadilly,Cockfosters,10,90,,5,60,,TRUE,8 car trains: cars 4 (3rd door) and 5 (1st door),False,,\n" +
			extraServices,
		"Lifts.csv": "StationUniqueId,LiftUniqueId,LiftId,NationalRailUprn,LiftName,FriendlyName,FromAreas,IntermediateAreas,IntermediateAreas2,ToAreas,LimitedCapacityLift,LiftNotes\n" +
			"HUBXYZ,HUBXYZ-Lift-J 1,1,,,Lift A,HUBXYZ-1000038-BookJ-2,,,HUBXYZ-1000038-JubEB-5|HUBXYZ-1000038-JubWB-8,False,\n" +
			"HUBXYZ,HUBXYZ-Lift-D 1,2,,,Lift B,HUBXYZ-1003008-NORTH-3,,,HUBXYZ-1003008-DLR M-1,False,\n",
		"StationPoints.csv": "UniqueId,StationUniqueId,AreaName,AreaId,Level,Lat,Lon,FriendlyName\n" +
			"HUBXYZ-1000038-VicE-5,HUBXYZ,VicE,5,0,51.5,-0.12,VicE\n",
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
	return buf.Bytes()
}

func TestStationLookups(t *testing.T) {
	data, err := ref.ParseStationData(stationZip(t, "", "", ""))
	if err != nil {
		t.Fatalf("ParseStationData: %v", err)
	}

	for _, tc := range []struct{ in, want string }{
		{"940GZZLUXYZ", "HUBXYZ"},   // stop area via services to hub
		{"9400ZZLUXYZ1", "HUBXYZ"},  // platform code to hub
		{"HUBXYZ", "HUBXYZ"},        // hub identity
		{"910GABC", "910GABC"},      // plain station maps to itself
		{"9400ZZLGABC1", "910GABC"}, // plain platform code
		{"UNKNOWN", "UNKNOWN"},      // unknown ids pass through
	} {
		if got := data.Hub(tc.in); got != tc.want {
			t.Errorf("Hub(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	lifts := data.Lifts("940GZZLUXYZ")
	if len(lifts) != 2 {
		t.Fatalf("Lifts(stop area) = %d lifts, want 2 via the hub", len(lifts))
	}
	if got := len(data.Lifts("HUBXYZ")); got != 2 {
		t.Fatalf("Lifts(hub) = %d, want 2", got)
	}
	if got := data.Lifts("910GABC"); len(got) != 0 {
		t.Fatalf("Lifts(plain station) = %d, want none", len(got))
	}
	var jubileeLift, dlrLift ref.Lift
	for _, l := range lifts {
		switch l.ID {
		case "HUBXYZ-Lift-J 1":
			jubileeLift = l
		case "HUBXYZ-Lift-D 1":
			dlrLift = l
		}
	}
	if jubileeLift.ID == "" || dlrLift.ID == "" {
		t.Fatalf("Lifts() ids = %v, want both test lifts", lifts)
	}
	if !ref.LiftServesLine(jubileeLift, "jubilee") {
		t.Errorf("jubilee lift does not serve jubilee")
	}
	if ref.LiftServesLine(jubileeLift, "dlr") {
		t.Errorf("jubilee lift serves dlr, want it narrowed out")
	}
	if !ref.LiftServesLine(dlrLift, "dlr") {
		t.Errorf("DLR lift does not serve dlr")
	}
	if ref.LiftServesLine(dlrLift, "jubilee") {
		t.Errorf("DLR lift serves jubilee, want it narrowed out")
	}

	rows := data.LevelAccess("940GZZLUXYZ", "victoria")
	if len(rows) != 2 {
		t.Fatalf("LevelAccess(stop area, victoria) = %d rows, want 2", len(rows))
	}
	if rows[0].Towards == "" || rows[0].Location == "" || !rows[0].Designated {
		t.Errorf("LevelAccess row = %+v, want direction, location text and designated point", rows[0])
	}
	if got := data.LevelAccess("940GZZLUXYZ", "central"); len(got) != 0 {
		t.Errorf("LevelAccess(stop area, central) = %d rows, want none", len(got))
	}
}

// TestLiftServesLineRealCodes matches area labels sampled from the real feed:
// the 3-letter line codes on the area segment, a generic NORTH area that must
// not count as the Northern line, and generic labels that name no line.
func TestLiftServesLineRealCodes(t *testing.T) {
	lift := func(areas ...string) ref.Lift { return ref.Lift{Station: "HUBX", ID: "L1", Areas: areas} }
	for _, tc := range []struct {
		name  string
		areas []string
		line  string
		want  bool
	}{
		{"bakerloo", []string{"HUBPAD-1000174-BakSB-1"}, "bakerloo", true},
		{"central", []string{"HUBBDS-1000025-CenEB-2"}, "central", true},
		{"circle", []string{"HUBKGX-1000129-CirEB-1"}, "circle", true},
		{"district", []string{"940GZZLUACT-1000002-DisWB-2"}, "district", true},
		{"hammersmith-city", []string{"940GZZLUESQ-1000078-HamWB-2"}, "hammersmith-city", true},
		{"jubilee", []string{"940GZZLUBMY-1000021-Jubil-2", "HUBBDS-1000025-JubNB-4"}, "jubilee", true},
		{"metropolitan", []string{"940GZZLUHGD-1000111-MetEB-1"}, "metropolitan", true},
		{"northern", []string{"940GZZLUBOR-1000026-NorNB-3"}, "northern", true},
		{"piccadilly", []string{"940GZZLUCAR-1000035-PiccS-2"}, "piccadilly", true},
		{"victoria", []string{"HUBCUS-1001079-VIC-4"}, "victoria", true},
		{"waterloo-city", []string{"HUBBAN-1000013-Water-9"}, "waterloo-city", true},
		{"dlr", []string{"940GZZDLABR-1003006-DLRN-3"}, "dlr", true},
		{"elizabeth", []string{"HUBCUS-1001079-EL EB-5"}, "elizabeth", true},
		{"north area is not the northern line", []string{"HUBCAW-1003008-NORTH-3"}, "northern", false},
		{"north area is not the northern line for dlr", []string{"HUBCAW-1003008-NORTH-3"}, "dlr", false},
		{"booking hall names no line", []string{"HUBCAN-1000039-BookH-5"}, "jubilee", false},
		{"mezzanine names no line", []string{"HUBSRA-1000226-MEZ-4"}, "central", false},
		{"jubilee areas do not serve dlr", []string{"HUBBDS-1000025-JubNB-4"}, "dlr", false},
		{"unknown line matches nothing", []string{"HUBBDS-1000025-CenEB-2"}, "london-overground", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ref.LiftServesLine(lift(tc.areas...), tc.line); got != tc.want {
				t.Errorf("LiftServesLine(%v, %q) = %v, want %v", tc.areas, tc.line, got, tc.want)
			}
		})
	}
}

func TestStationLoaderDailyRefresh(t *testing.T) {
	v1 := stationZip(t, "", "", "")
	v2 := stationZip(t,
		"HUBNEW,New Hub,2,HUBNEW,FALSE,HUBNEW-Outside,False,,False,False,False,False,False,False\n",
		"HUBNEW-Plat01-NB-victoria,HUBNEW,1,Northbound,,Northbound Platform 1,TRUE,FALSE,,TRUE\n",
		"HUBNEW-Plat01-NB-victoria,940GZZLUNEW,victoria,Brixton,0,85,,0,50,,TRUE,2 centre doors on car 5,False,,\n")
	var calls atomic.Int64
	var etag atomic.Value
	var sentINM atomic.Value
	var sent304 atomic.Bool
	etag.Store("v1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != ref.StationDataPath {
			http.NotFound(w, r)
			return
		}
		body := v1
		tag := "v1"
		if etag.Load().(string) == "v2" {
			body = v2
			tag = "v2"
		}
		sentINM.Store(r.Header.Get("If-None-Match"))
		if r.Header.Get("If-None-Match") == tag {
			sent304.Store(true)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", tag)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	clock := &fakeClock{now: time.Now()}
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL), tfl.WithClock(clock))
	loader := ref.NewStationLoader(client, clock)

	first, err := loader.Load(t.Context())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := first.Hub("940GZZLUXYZ"); got != "HUBXYZ" {
		t.Fatalf("Hub = %q, want HUBXYZ", got)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}

	clock.advance(23 * time.Hour)
	if _, err := loader.Load(t.Context()); err != nil {
		t.Fatalf("Load within a day: %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls after 23h = %d, want still 1 (daily refresh)", n)
	}

	// Past the 24h refresh but inside the client's 10m stale window, so the
	// revalidation is conditional: If-None-Match carries the cached ETag and
	// the feed answers 304.
	clock.advance(65 * time.Minute)
	second, err := loader.Load(t.Context())
	if err != nil {
		t.Fatalf("Load after a day: %v", err)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("calls after 25h = %d, want 2 (revalidated, feed unchanged)", n)
	}
	if got, _ := sentINM.Load().(string); got != "v1" {
		t.Fatalf("revalidation If-None-Match = %q, want the cached ETag v1", got)
	}
	if !sent304.Load() {
		t.Fatalf("revalidation did not answer 304 for a matching ETag")
	}
	if got := second.Hub("940GZZLUXYZ"); got != "HUBXYZ" {
		t.Fatalf("Hub after 304 = %q, want HUBXYZ kept", got)
	}

	etag.Store("v2")
	clock.advance(25 * time.Hour)
	third, err := loader.Load(t.Context())
	if err != nil {
		t.Fatalf("Load on changed feed: %v", err)
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("calls = %d, want 3", n)
	}
	if got := third.Hub("940GZZLUNEW"); got != "HUBNEW" {
		t.Fatalf("Hub(new station) = %q, want HUBNEW from the refreshed feed", got)
	}
}
