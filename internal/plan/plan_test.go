package plan

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl/tfltest"
)

// fakeBackend serves recorded fixtures by request path and records what
// the planner asked for. Unknown paths answer 404, which the planner
// treats as a feed with no data. Paths holding a fail fragment answer 500
// so a test can take one feed down. Status responses are filtered to the
// line ids the path asks for, so a test fails when the planner stops
// asking for a line it needs.
type fakeBackend struct {
	t       *testing.T
	journey string
	// journeyByPref serves a different recording per backend journey
	// preference, so a test can give LeastTime and LeastInterchange
	// distinct answers. The key is the backend value, such as
	// LeastTime; empty uses journey.
	journeyByPref map[string]string
	status        string
	fail          []string
	mu            sync.Mutex
	seen          []string
}

func (f *fakeBackend) fixture(name string) []byte {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		f.t.Fatalf("reading fixture %s: %v", name, err)
	}
	return raw
}

func (f *fakeBackend) RoundTrip(req *http.Request) (*http.Response, error) {
	path := req.URL.EscapedPath()
	if req.URL.RawQuery != "" {
		path += "?" + req.URL.RawQuery
	}
	f.mu.Lock()
	f.seen = append(f.seen, path)
	f.mu.Unlock()

	for _, fragment := range f.fail {
		if strings.Contains(path, fragment) {
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"httpStatusCode":500}`))),
				Header:     http.Header{},
			}, nil
		}
	}
	body, code := []byte(`{}`), http.StatusOK
	switch {
	case strings.Contains(path, "/Journey/JourneyResults"):
		name := f.journey
		for pref, fixture := range f.journeyByPref {
			if strings.Contains(path, "journeyPreference="+pref) {
				name = fixture
				break
			}
		}
		body = f.fixture(name)
	case strings.Contains(path, "/Status"):
		status := f.status
		if status == "" {
			status = "line_status_northern_detail.json"
		}
		body = filterStatus(f.t, f.fixture(status), path)
	case strings.Contains(path, "/Disruptions/Lifts/v2"):
		body = f.fixture("lifts_v2.json")
	case strings.Contains(path, "/Disruptions/Lifts"):
		body = f.fixture("lifts_v1.json")
	case strings.Contains(path, "/Mode/bus/Disruption"):
		body = f.fixture("stop_disr_bus.trimmed.json")
	case strings.Contains(path, "/Disruption"):
		body = f.fixture("stop_disr_rail.json")
	case strings.Contains(path, "/Road/"):
		body = f.fixture("road_disruption_all.trimmed.json")
	case strings.Contains(path, "/Live"):
		if strings.Contains(strings.ToLower(path), "/crowding/940gzzluksx/") {
			body = f.fixture("crowd_live_kx.json")
		} else {
			code = http.StatusNotFound
		}
	case strings.Contains(strings.ToLower(path), "/crowding/"):
		if strings.Contains(strings.ToLower(path), "/crowding/940gzzluksx") {
			body = f.fixture("crowd_typ_kx_all_days.json")
		} else {
			code = http.StatusNotFound
		}
	case strings.Contains(path, "/Route/Sequence/"):
		body = []byte(tfltest.RouteSequenceAnswer(path))
	case strings.Contains(path, "/Arrivals"):
		if strings.Contains(path, "northern") {
			body = f.fixture("arr_line_northern_kx.json")
		} else {
			code = http.StatusNotFound
		}
	default:
		code = http.StatusNotFound
		body = []byte(`{"httpStatusCode":404}`)
	}
	return &http.Response{
		StatusCode: code,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Header:     http.Header{},
	}, nil
}

func (f *fakeBackend) saw(fragment string) bool {
	return f.sawCount(fragment) > 0
}

func (f *fakeBackend) sawCount(fragment string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	want := strings.ToLower(fragment)
	for _, path := range f.seen {
		if strings.Contains(strings.ToLower(path), want) {
			n++
		}
	}
	return n
}

// filterStatus keeps only the fixture lines the request asks for, so a
// test fails when the planner stops requesting a line its notes need.
func filterStatus(t *testing.T, raw []byte, path string) []byte {
	t.Helper()
	_, after, _ := strings.Cut(path, "/Line/")
	idsPart, _, _ := strings.Cut(after, "/Status")
	want := map[string]bool{}
	for _, id := range strings.Split(idsPart, ",") {
		if unescaped, err := url.PathUnescape(id); err == nil {
			id = unescaped
		}
		want[strings.ToLower(id)] = true
	}
	var lines []map[string]any
	if err := json.Unmarshal(raw, &lines); err != nil {
		t.Fatalf("filtering status fixture: %v", err)
	}
	kept := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		id, _ := line["id"].(string)
		if want[strings.ToLower(id)] {
			kept = append(kept, line)
		}
	}
	out, err := json.Marshal(kept)
	if err != nil {
		t.Fatalf("filtering status fixture: %v", err)
	}
	return out
}

func testPlanner(t *testing.T, journey string) (*Planner, *fakeBackend) {
	t.Helper()
	backend := &fakeBackend{t: t, journey: journey}
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}))
	planner := NewPlanner(client)
	planner.Now = func() time.Time {
		return time.Date(2026, time.December, 3, 15, 0, 0, 0, time.UTC)
	}
	return planner, backend
}

func testPlannerAt(t *testing.T, journey string, now time.Time) (*Planner, *fakeBackend) {
	t.Helper()
	planner, backend := testPlanner(t, journey)
	planner.Now = func() time.Time { return now }
	return planner, backend
}

func legByLine(legs []Leg, line string) *Leg {
	for i := range legs {
		if legs[i].Line == line {
			return &legs[i]
		}
	}
	return nil
}

func hasKind(leg *Leg, kind issues.Kind) bool {
	for _, issue := range leg.Issues {
		if issue.Kind == kind {
			return true
		}
	}
	return false
}

func TestPlanEnrichmentFanOut(t *testing.T) {
	times := Times{DepartAt: "2026-12-03T11:19:00+00:00"}

	t.Run("tube plan joins every feed over one fake transport", func(t *testing.T) {
		planner, backend := testPlanner(t, "j_kx_cw.json")
		got, err := planner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF", Preferences{}, times, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if len(got.Options) != 3 {
			t.Fatalf("Plan returned %d options, want 3", len(got.Options))
		}
		first := got.Options[0]
		if len(first.Legs) != 2 {
			t.Fatalf("first option has %d legs, want 2", len(first.Legs))
		}
		northern := legByLine(first.Legs, "northern")
		if northern == nil {
			t.Fatalf("first option legs = %v, want a northern leg", first.Legs)
		}
		if northern.Start.Hour() != 11 || northern.Start.Minute() != 19 {
			t.Errorf("northern leg starts at %v, want 11:19", northern.Start)
		}
		if northern.Timetable || northern.StatusUnknown {
			t.Errorf("northern leg = %+v, want live times with known status", northern)
		}
		jubilee := legByLine(first.Legs, "jubilee")
		if jubilee == nil {
			t.Fatalf("first option has no jubilee leg")
		}
		if !hasKind(jubilee, issues.KindLiftOutage) {
			t.Errorf("jubilee leg issues = %v, want a lift outage at Canary Wharf", jubilee.Issues)
		}
		if !hasKind(jubilee, issues.KindStationClosure) {
			t.Errorf("jubilee leg issues = %v, want the Canary Wharf station notice", jubilee.Issues)
		}
		if !hasKind(northern, issues.KindCrowding) {
			t.Errorf("northern leg issues = %v, want typical crowding at King's Cross", northern.Issues)
		}
		for _, leg := range first.Legs {
			if hasKind(&leg, issues.KindLineStatus) || hasKind(&leg, issues.KindPlannedWork) {
				t.Errorf("leg %+v carries a line issue, want none: the Camden-Kennington works miss this section", leg)
			}
		}
		if got.Options[0].Fare == nil || *got.Options[0].Fare != 310 {
			t.Errorf("first option fare = %v, want 310p", got.Options[0].Fare)
		}
		for _, fragment := range []string{
			"/Journey/JourneyResults",
			"/Line/" + strings.Join(issues.RailLines, ",") + "/Status/2026-12-03T11:19",
			"/StopPoint/",
			"/Disruption",
			"/Disruptions/Lifts/v2",
			"/Disruptions/Lifts/",
			"/Mode/bus/Disruption",
			"/Road/all/Disruption",
			"/crowding/940GZZLUKSX",
		} {
			if !backend.saw(fragment) {
				t.Errorf("planner never fetched %q", fragment)
			}
		}
	})

	t.Run("legs starting within the hour use live crowding", func(t *testing.T) {
		planner, backend := testPlannerAt(t, "j_kx_cw.json", time.Date(2026, time.December, 3, 11, 0, 0, 0, time.UTC))
		got, err := planner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF", Preferences{}, times, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if !backend.saw("/crowding/940GZZLUKSX/Live") {
			t.Errorf("planner never read live crowding for the boarding station")
		}
		northern := legByLine(got.Options[0].Legs, "northern")
		if northern == nil {
			t.Fatalf("first option has no northern leg")
		}
		if !hasKind(northern, issues.KindCrowding) {
			t.Errorf("northern leg issues = %v, want live crowding", northern.Issues)
		}
	})

	t.Run("rail legs carry timetable times with unknown status", func(t *testing.T) {
		planner, _ := testPlanner(t, "j_bx_t5.json")
		got, err := planner.Plan(t.Context(), "940GZZLUVIC", "910GHTRWTM5", Preferences{Optimise: "fastest"}, times, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		var rail *Leg
		for _, option := range got.Options {
			if rail = legByLine(option.Legs, "heathrow-express"); rail != nil {
				break
			}
		}
		if rail == nil {
			t.Fatalf("no heathrow-express leg planned")
		}
		if !rail.Timetable || !rail.StatusUnknown {
			t.Errorf("rail leg = %+v, want timetable times with unknown status", rail)
		}
		if got.Options[0].Fare == nil || *got.Options[0].Fare != 2910 {
			t.Errorf("first option fare = %v, want 2910p", got.Options[0].Fare)
		}
	})

	t.Run("typical crowding is fetched once per station, never for bus stops", func(t *testing.T) {
		planner, backend := testPlanner(t, "j_sat_dalston_canadawater.trimmed.json")
		_, err := planner.Plan(t.Context(), "910GDALS", "910GCNDAW",
			Preferences{}, Times{DepartAt: "2026-12-05T13:00:00+00:00"}, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if got := backend.sawCount("/crowding/940GZZLUAGL"); got != 1 {
			t.Errorf("boarding station crowding fetched %d times, want once", got)
		}
		if backend.saw("/crowding/490") {
			t.Errorf("planner fetched crowding for a bus stop, which has none")
		}
		// A bus leaving within the hour asks for live readings too.
		leaving, leavingBackend := testPlannerAt(t, "j_kx_cw_multimodal.json", time.Date(2026, time.December, 3, 11, 20, 0, 0, time.UTC))
		if _, err := leaving.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF",
			Preferences{}, Times{DepartAt: "2026-12-03T11:20:00+00:00"}, CallOptions{}); err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if got := leavingBackend.sawCount("/crowding/490"); got != 0 {
			t.Errorf("planner asked %d times for live crowding at bus stops, which have none", got)
		}
		shared, sharedBackend := testPlanner(t, "j_sun_0830_hayes_slough.trimmed.json")
		_, err = shared.Plan(t.Context(), "910GHAYESAH", "910GSLOUGH",
			Preferences{}, Times{ArriveBy: "2026-12-06T08:30:00+00:00"}, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if got := sharedBackend.sawCount("/crowding/910GHAYESAH"); got != 1 {
			t.Errorf("shared station crowding fetched %d times, want once", got)
		}
	})

	t.Run("a failed feed is reported without failing the plan", func(t *testing.T) {
		planner, backend := testPlanner(t, "j_kx_cw.json")
		backend.fail = []string{"/Disruptions/Lifts"}
		got, err := planner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF",
			Preferences{}, Times{DepartAt: "2026-12-03T11:19:00+00:00"}, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if len(got.Options) == 0 {
			t.Fatalf("Plan returned no options despite only the lift feed failing")
		}
		if !slices.Contains(got.Degraded, "lift") {
			t.Errorf("Result.Degraded = %v, want it to name the failed lift feed", got.Degraded)
		}
	})

	t.Run("cable car legs carry timetable times with unknown status", func(t *testing.T) {
		planner, _ := testPlanner(t, "j_cablecar.json")
		got, err := planner.Plan(t.Context(), "940GZZDLRVS", "940GZZDLGEL", Preferences{}, times, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		var found bool
		for _, option := range got.Options {
			if leg := legByLine(option.Legs, "london-cable-car"); leg != nil {
				found = true
				if !leg.Timetable || !leg.StatusUnknown {
					t.Errorf("cable car leg = %+v, want timetable times with unknown status", leg)
				}
			}
		}
		if !found {
			t.Fatalf("no cable car leg planned")
		}
	})
}

func TestPlanTestdataHoldsNoKeys(t *testing.T) {
	offending, err := tfltest.FindKeyedFiles("testdata")
	if err != nil {
		t.Fatalf("scanning testdata: %v", err)
	}
	if len(offending) > 0 {
		t.Errorf("fixtures holding a key value: %v", offending)
	}
}
