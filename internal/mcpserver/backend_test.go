package mcpserver

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl/tfltest"
)

// fakeBackend serves recorded fixtures by request path and records what was
// asked for. Fields change what one test needs; unknown paths answer 404,
// which the planner treats as a feed with no data.
type fakeBackend struct {
	t *testing.T
	// journey and status name the recorded journey and line status.
	journey string
	status  string
	// fail holds path fragments that answer 500.
	fail []string
	// statusBody replaces the recorded line status, and liftsBody the
	// recorded lift faults.
	statusBody string
	liftsBody  string
	// bikesBody replaces the recorded bike docks.
	bikesBody string
	// stationData serves the station data zip, which is otherwise absent.
	stationData bool
	// plant is text added to every description, reason and message the
	// backend sends, the way it might echo something it should not.
	plant string

	mu   sync.Mutex
	seen []string
}

func newBackend(t *testing.T) *fakeBackend {
	return &fakeBackend{t: t, journey: "j_kx_cw.json", status: "line_status_northern_detail.json"}
}

// fixture reads a recorded response from the packages that own them.
func (f *fakeBackend) fixture(name string) []byte {
	f.t.Helper()
	for _, dir := range []string{"testdata", "../plan/testdata", "../tfl/tfltest/testdata"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			return raw
		}
	}
	f.t.Errorf("no fixture %s", name)
	return nil
}

// stopRecords are the station records the tests resolve and list.
var stopRecords = map[string]string{
	"940GZZLUKSX": `{"id":"940GZZLUKSX","commonName":"King's Cross St. Pancras Underground Station","lat":51.5306,"lon":-0.1233,"modes":["tube"],"icsCode":"1000129","lines":[{"id":"northern"},{"id":"victoria"}]}`,
	"940GZZLUCYF": `{"id":"940GZZLUCYF","commonName":"Canary Wharf Underground Station","lat":51.5036,"lon":-0.0183,"modes":["tube"],"icsCode":"1000038","lines":[{"id":"jubilee"}]}`,
	"HUBKGX":      `{"id":"HUBKGX","commonName":"King's Cross & St Pancras International","lat":51.5309,"lon":-0.1233,"modes":["bus","national-rail","tube"],"children":[{"id":"490G000479","stopType":"NaptanOnstreetBusCoachStopPair","modes":["bus"]},{"id":"910GKNGX","stopType":"NaptanRailStation","modes":["national-rail"]},{"id":"940GZZLUKSX","stopType":"NaptanMetroStation","modes":["tube"]}]}`,
	"490G000549":  `{"id":"490G000549","commonName":"Brixton Road / Brixton Police Station","stopType":"NaptanOnstreetBusCoachStopCluster","modes":["bus"],"children":[{"id":"490000031S","stopType":"NaptanPublicBusCoachTram","modes":["bus"]},{"id":"490007523D","stopType":"NaptanPublicBusCoachTram","modes":["bus"]}]}`,
	"HUBBRX":      `{"id":"HUBBRX","commonName":"Brixton","lat":51.462961,"lon":-0.114531,"modes":["tube","bus"],"icsCode":"1000031","lines":[{"id":"victoria"},{"id":"southeastern"}]}`,
}

func (f *fakeBackend) RoundTrip(req *http.Request) (*http.Response, error) {
	resp := f.serve(req)
	// The station data zip has no free text to plant in.
	if f.plant == "" || resp.StatusCode != http.StatusOK || strings.HasPrefix(req.URL.Path, "/stationdata/") {
		return resp, nil
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, err
	}
	appendText(decoded, f.plant)
	if body, err = json.Marshal(decoded); err != nil {
		return nil, err
	}
	return answer(resp.StatusCode, body), nil
}

// appendText appends text to every free-text field of a decoded response.
func appendText(value any, text string) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			appendText(item, text)
		}
	case map[string]any:
		for key, item := range value {
			if said, ok := item.(string); ok && said != "" && (key == "description" || key == "reason" || key == "message" || key == "comments") {
				value[key] = said + " " + text
				continue
			}
			appendText(item, text)
		}
	}
}

func (f *fakeBackend) serve(req *http.Request) *http.Response {
	path := req.URL.EscapedPath()
	f.mu.Lock()
	f.seen = append(f.seen, path+"?"+req.URL.RawQuery)
	f.mu.Unlock()
	for _, fragment := range f.fail {
		if strings.Contains(path, fragment) {
			return answer(http.StatusInternalServerError, nil)
		}
	}
	switch {
	case strings.HasPrefix(path, "/Journey/JourneyResults/"):
		return f.journeyAnswer(req.URL.Path)
	case strings.HasPrefix(path, "/StopPoint/Search/"):
		if strings.EqualFold(req.URL.Path, "/StopPoint/Search/brixton") {
			return answer(http.StatusOK, f.fixture("stop_search_brixton.json"))
		}
		// Two same-named places 8 km apart.
		if req.URL.Path == "/StopPoint/Search/Twin Hall" {
			return answer(http.StatusOK, []byte(`{"matches":[{"id":"490A","name":"Twin Hall","lat":51.50,"lon":-0.12},{"id":"490B","name":"Twin Hall","lat":51.57,"lon":-0.12}]}`))
		}
		return answer(http.StatusOK, []byte(`{"matches":[]}`))
	case path == "/status/yellowbannermessages":
		return answer(http.StatusOK, f.fixture("yellowbanner.json"))
	case strings.HasPrefix(path, "/Line/Mode/") && strings.HasSuffix(path, "/Status"):
		return answer(http.StatusOK, f.modeStatusAnswer(strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/Line/Mode/"), "/Status")))
	case strings.Contains(path, "nosuchline"):
		return answer(http.StatusNotFound, nil)
	case strings.Contains(path, "/Status"):
		return answer(http.StatusOK, f.statusAnswer(req.URL.Path))
	case path == "/stationdata/tfl-stationdata-detailed.zip" && f.stationData:
		return answer(http.StatusOK, f.fixture("tfl-stationdata-detailed.zip"))
	case strings.Contains(path, "/Route/Sequence/"):
		return answer(http.StatusOK, []byte(tfltest.RouteSequenceAnswer(path)))
	case path == "/BikePoint":
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.bikesBody != "" {
			return answer(http.StatusOK, []byte(f.bikesBody))
		}
		return answer(http.StatusOK, f.fixture("bikepoint.json"))
	case strings.HasPrefix(strings.ToLower(path), "/crowding/"):
		return f.crowdingAnswer(path)
	case strings.Contains(path, "/Disruptions/Lifts/v2"):
		if f.liftsBody != "" {
			return answer(http.StatusOK, []byte(f.liftsBody))
		}
		return answer(http.StatusOK, f.fixture("lifts_v2.json"))
	case strings.Contains(path, "/Disruptions/Lifts"):
		return answer(http.StatusOK, f.fixture("lifts_v1.json"))
	case strings.Contains(path, "/Mode/bus/Disruption"):
		return answer(http.StatusOK, f.fixture("stop_disr_bus.trimmed.json"))
	case strings.HasPrefix(path, "/StopPoint/") && strings.HasSuffix(path, "/Disruption"):
		return answer(http.StatusOK, f.noticeAnswer(strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/StopPoint/"), "/Disruption")))
	case strings.Contains(path, "/Disruption") && !strings.HasPrefix(path, "/Road/"):
		return answer(http.StatusOK, f.fixture("stop_disr_rail.json"))
	case strings.HasPrefix(path, "/Road/"):
		return answer(http.StatusOK, f.fixture("road_disruption_all.trimmed.json"))
	case strings.HasPrefix(path, "/StopPoint/") && strings.HasSuffix(path, "/Arrivals"):
		return f.boardAnswer(strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/StopPoint/"), "/Arrivals"))
	case strings.Contains(path, "/Arrivals"):
		if strings.Contains(path, "northern") {
			return answer(http.StatusOK, f.fixture("arr_line_northern_kx.json"))
		}
		return answer(http.StatusNotFound, nil)
	case strings.HasPrefix(path, "/StopPoint/"):
		return f.stopAnswer(strings.TrimPrefix(req.URL.Path, "/StopPoint/"))
	default:
		return answer(http.StatusNotFound, nil)
	}
}

// journeyAnswer resolves postcodes as the planner does when asked to the
// resolver's anchor, and answers every other journey with the recording.
func (f *fakeBackend) journeyAnswer(path string) *http.Response {
	from, to, _ := strings.Cut(strings.TrimPrefix(path, "/Journey/JourneyResults/"), "/to/")
	if to == "940GZZLUKSX" {
		if from == "SE1 9SG" || from == "W1B 5AN" || from == "E8 3DL" || from == "20 Air Street, London W1B 5AN" {
			return answer(http.StatusOK, f.fixture("journey_resolve_postcode.json"))
		}
		return answer(http.StatusNotFound, nil)
	}
	return answer(http.StatusOK, f.fixture(f.journey))
}

// boards are the recorded live departure boards by stop. Hubs, stop pairs
// and rail platforms answer with an empty board, as the backend does.
var boards = map[string]string{
	"940GZZLUKSX": "arr_tube_kx.json",
	"940GZZDLCAN": "arr_dlr_canwharf.json",
	"490000031S":  "arr_bus_brixton.json",
	"490007523D":  "",
	"940GZZALGWP": "",
	"910GKNGX":    "",
	"HUBKGX":      "",
	"490G000549":  "",
}

// boardAnswer serves one stop's departure board.
func (f *fakeBackend) boardAnswer(id string) *http.Response {
	name, ok := boards[id]
	switch {
	case !ok:
		return answer(http.StatusNotFound, nil)
	case name == "":
		return answer(http.StatusOK, []byte(`[]`))
	default:
		return answer(http.StatusOK, f.fixture(name))
	}
}

// statusAnswer keeps only the lines asked for.
func (f *fakeBackend) statusAnswer(path string) []byte {
	_, after, _ := strings.Cut(path, "/Line/")
	idsPart, _, _ := strings.Cut(after, "/Status")
	ids := strings.Split(idsPart, ",")
	f.mu.Lock()
	recorded := []byte(f.statusBody)
	f.mu.Unlock()
	if len(recorded) == 0 {
		recorded = f.fixture(f.status)
	}
	var lines []map[string]any
	if err := json.Unmarshal(recorded, &lines); err != nil {
		f.t.Errorf("status fixture: %v", err)
	}
	lines = slices.DeleteFunc(lines, func(line map[string]any) bool {
		id, _ := line["id"].(string)
		return !slices.Contains(ids, id)
	})
	out, err := json.Marshal(lines)
	if err != nil {
		f.t.Errorf("status fixture: %v", err)
	}
	return out
}

// modeStatusAnswer keeps the recorded lines of the modes asked for.
func (f *fakeBackend) modeStatusAnswer(modes string) []byte {
	recorded := f.fixture("line_status_rail.json")
	if modes == "bus" {
		f.mu.Lock()
		recorded = []byte(f.statusBody)
		f.mu.Unlock()
		if len(recorded) == 0 {
			recorded = f.fixture("line_status_bus.trimmed.json")
		}
	}
	var lines []map[string]any
	if err := json.Unmarshal(recorded, &lines); err != nil {
		f.t.Errorf("status fixture: %v", err)
	}
	lines = slices.DeleteFunc(lines, func(line map[string]any) bool {
		mode, _ := line["modeName"].(string)
		return !slices.Contains(strings.Split(modes, ","), mode)
	})
	out, err := json.Marshal(lines)
	if err != nil {
		f.t.Errorf("status fixture: %v", err)
	}
	return out
}

// noticeAnswer keeps the recorded station notices of the stops asked for.
func (f *fakeBackend) noticeAnswer(ids string) []byte {
	var notices []map[string]any
	if err := json.Unmarshal(f.fixture("stop_disr_rail.json"), &notices); err != nil {
		f.t.Errorf("notice fixture: %v", err)
	}
	asked := strings.Split(ids, ",")
	notices = slices.DeleteFunc(notices, func(notice map[string]any) bool {
		atco, _ := notice["atcoCode"].(string)
		station, _ := notice["stationAtcoCode"].(string)
		return !slices.Contains(asked, atco) && !slices.Contains(asked, station)
	})
	out, err := json.Marshal(notices)
	if err != nil {
		f.t.Errorf("notice fixture: %v", err)
	}
	return out
}

// crowdingAnswer has readings for King's Cross only, as the backend has
// none for most stations.
func (f *fakeBackend) crowdingAnswer(path string) *http.Response {
	switch strings.ToLower(path) {
	case "/crowding/940gzzluksx":
		return answer(http.StatusOK, f.fixture("crowd_typ_kx_all_days.json"))
	case "/crowding/940gzzluksx/live":
		return answer(http.StatusOK, f.fixture("crowd_live_kx.json"))
	}
	if strings.HasSuffix(path, "/Live") {
		return answer(http.StatusOK, []byte(`{"dataAvailable":false}`))
	}
	return answer(http.StatusOK, []byte(`{"isFound":false}`))
}

// stopAnswer serves one record, or a list for a batch of ids.
func (f *fakeBackend) stopAnswer(ids string) *http.Response {
	var found []string
	for id := range strings.SplitSeq(ids, ",") {
		if record, ok := stopRecords[id]; ok {
			found = append(found, record)
		}
	}
	switch {
	case len(found) == 0:
		return answer(http.StatusNotFound, nil)
	case !strings.Contains(ids, ","):
		return answer(http.StatusOK, []byte(found[0]))
	default:
		return answer(http.StatusOK, []byte("["+strings.Join(found, ",")+"]"))
	}
}

// setStatus changes the line status between two calls.
func (f *fakeBackend) setStatus(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusBody = body
}

// saw reports whether any fetched path holds fragment.
func (f *fakeBackend) saw(fragment string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.seen, func(path string) bool { return strings.Contains(path, fragment) })
}

// journeys lists the journey paths fetched, unescaped.
func (f *fakeBackend) journeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, path := range f.seen {
		if rest, ok := strings.CutPrefix(path, "/Journey/JourneyResults/"); ok {
			unescaped, err := url.PathUnescape(rest)
			if err != nil {
				f.t.Errorf("journey path: %v", err)
			}
			out = append(out, unescaped)
		}
	}
	return out
}

func answer(code int, body []byte) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(body)), Header: http.Header{}}
}
