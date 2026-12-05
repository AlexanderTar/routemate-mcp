package main

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// fixtureDirs hold the recorded responses, relative to this directory.
var fixtureDirs = []string{
	"testdata", "../internal/mcpserver/testdata", "../internal/plan/testdata",
	"../internal/issues/testdata", "../internal/tfl/tfltest/testdata",
}

// stop is one station the recorded backend knows.
type stop struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	ICS   string   `json:"icsId,omitempty"`
	Lat   float64  `json:"lat"`
	Lon   float64  `json:"lon"`
	Modes []string `json:"modes"`
	lines []string
}

// stops answer place searches and stop records, whatever the scenario.
var stops = []stop{
	{ID: "940GZZLUKSX", Name: "King's Cross St. Pancras Underground Station", ICS: "1000129", Lat: 51.5306, Lon: -0.1233, Modes: []string{"tube"}, lines: []string{"northern", "victoria", "piccadilly"}},
	{ID: "940GZZLUCYF", Name: "Canary Wharf Underground Station", ICS: "1000038", Lat: 51.5036, Lon: -0.0183, Modes: []string{"tube"}, lines: []string{"jubilee"}},
	{ID: "940GZZLUKWG", Name: "Kew Gardens Underground Station", ICS: "1000122", Lat: 51.4770, Lon: -0.2850, Modes: []string{"tube", "overground"}, lines: []string{"district", "mildmay"}},
	{ID: "940GZZLUECT", Name: "Earl's Court Underground Station", ICS: "1000075", Lat: 51.4920, Lon: -0.1934, Modes: []string{"tube"}, lines: []string{"district", "piccadilly"}},
	{ID: "910GHAYESAH", Name: "Hayes & Harlington Rail Station", ICS: "1001136", Lat: 51.5031, Lon: -0.4207, Modes: []string{"elizabeth-line"}, lines: []string{"elizabeth"}},
	{ID: "910GSLOUGH", Name: "Slough Rail Station", ICS: "1001265", Lat: 51.5119, Lon: -0.5915, Modes: []string{"elizabeth-line", "national-rail"}, lines: []string{"elizabeth"}},
	{ID: "940GZZLUOAK", Name: "Oakwood Underground Station", ICS: "1000170", Lat: 51.6476, Lon: -0.1318, Modes: []string{"tube"}, lines: []string{"piccadilly"}},
	{ID: "940GZZLUWYC", Name: "Wembley Central Underground Station", ICS: "1000250", Lat: 51.5519, Lon: -0.2963, Modes: []string{"tube", "overground"}, lines: []string{"bakerloo", "lioness"}},
	{ID: "940GZZLUOXC", Name: "Oxford Circus Underground Station", ICS: "1000173", Lat: 51.5152, Lon: -0.1415, Modes: []string{"tube"}, lines: []string{"bakerloo", "central", "victoria"}},
	{ID: "940GZZLUBXN", Name: "Brixton Underground Station", ICS: "1000031", Lat: 51.4627, Lon: -0.1145, Modes: []string{"tube"}, lines: []string{"victoria"}},
	{ID: "940GZZLUEAC", Name: "Elephant & Castle Underground Station", ICS: "1000073", Lat: 51.4943, Lon: -0.1001, Modes: []string{"tube"}, lines: []string{"bakerloo", "northern"}},
	{ID: "940GZZLUHR5", Name: "Heathrow Terminal 5 Underground Station", ICS: "1016430", Lat: 51.4723, Lon: -0.4890, Modes: []string{"tube", "elizabeth-line"}, lines: []string{"piccadilly", "elizabeth"}},
	{ID: "940GZZLUCWR", Name: "Canada Water Underground Station", ICS: "1000037", Lat: 51.4982, Lon: -0.0498, Modes: []string{"tube", "overground"}, lines: []string{"jubilee", "windrush"}},
	{ID: "910GDALS", Name: "Dalston Junction Rail Station", ICS: "1001089", Lat: 51.5461, Lon: -0.0751, Modes: []string{"overground"}, lines: []string{"windrush"}},
	{ID: "940GZZLUMGT", Name: "Moorgate Underground Station", ICS: "1000149", Lat: 51.5186, Lon: -0.0886, Modes: []string{"tube"}, lines: []string{"northern", "circle", "metropolitan"}},
	{ID: "940GZZLULVT", Name: "Liverpool Street Underground Station", ICS: "1000138", Lat: 51.5178, Lon: -0.0823, Modes: []string{"tube"}, lines: []string{"central", "circle", "metropolitan"}},
	{ID: "940GZZLULNB", Name: "London Bridge Underground Station", ICS: "1000139", Lat: 51.5055, Lon: -0.0864, Modes: []string{"tube"}, lines: []string{"jubilee", "northern"}},
	{ID: "940GZZLUPAC", Name: "Paddington Underground Station", ICS: "1000174", Lat: 51.5154, Lon: -0.1755, Modes: []string{"tube"}, lines: []string{"bakerloo", "circle", "district"}},
	{ID: "940GZZLUWLO", Name: "Waterloo Underground Station", ICS: "1000254", Lat: 51.5035, Lon: -0.1143, Modes: []string{"tube"}, lines: []string{"bakerloo", "jubilee", "northern"}},
	{ID: "940GZZLUPCC", Name: "Piccadilly Circus Underground Station", ICS: "1000179", Lat: 51.5098, Lon: -0.1342, Modes: []string{"tube"}, lines: []string{"bakerloo", "piccadilly"}},
	{ID: "940GZZLUGPK", Name: "Green Park Underground Station", ICS: "1000093", Lat: 51.5067, Lon: -0.1428, Modes: []string{"tube"}, lines: []string{"jubilee", "piccadilly", "victoria"}},
	{ID: "940GZZLUBND", Name: "Bond Street Underground Station", ICS: "1000025", Lat: 51.5142, Lon: -0.1494, Modes: []string{"tube", "elizabeth-line"}, lines: []string{"central", "jubilee", "elizabeth"}},
	{ID: "940GZZLUBST", Name: "Baker Street Underground Station", ICS: "1000011", Lat: 51.5226, Lon: -0.1571, Modes: []string{"tube"}, lines: []string{"bakerloo", "jubilee", "metropolitan"}},
	{ID: "940GZZLUVIC", Name: "Victoria Underground Station", ICS: "1000248", Lat: 51.4966, Lon: -0.1448, Modes: []string{"tube"}, lines: []string{"circle", "district", "victoria"}},
	{ID: "940GZZLUVXL", Name: "Vauxhall Underground Station", ICS: "1000247", Lat: 51.4861, Lon: -0.1238, Modes: []string{"tube"}, lines: []string{"victoria"}},
	{ID: "940GZZLUSKW", Name: "Stockwell Underground Station", ICS: "1000225", Lat: 51.4722, Lon: -0.1229, Modes: []string{"tube"}, lines: []string{"northern", "victoria"}},
	{ID: "940GZZLUTCR", Name: "Tottenham Court Road Underground Station", ICS: "1000235", Lat: 51.5165, Lon: -0.1306, Modes: []string{"tube", "elizabeth-line"}, lines: []string{"central", "northern", "elizabeth"}},
	{ID: "940GZZLUEUS", Name: "Euston Underground Station", ICS: "1000077", Lat: 51.5282, Lon: -0.1337, Modes: []string{"tube"}, lines: []string{"northern", "victoria"}},
	{ID: "940GZZLUFCN", Name: "Farringdon Underground Station", ICS: "1000080", Lat: 51.5201, Lon: -0.1051, Modes: []string{"tube", "elizabeth-line"}, lines: []string{"circle", "metropolitan", "elizabeth"}},
	{ID: "910GCANWHRF", Name: "Canary Wharf Rail Station (Elizabeth line)", ICS: "1001049", Lat: 51.5061, Lon: -0.0176, Modes: []string{"elizabeth-line"}, lines: []string{"elizabeth"}},
	{ID: "940GZZDLCAN", Name: "Canary Wharf DLR Station", ICS: "1018472", Lat: 51.5051, Lon: -0.0209, Modes: []string{"dlr"}, lines: []string{"dlr"}},
	{ID: "490G00000307", Name: "O2 Centre", ICS: "1000307", Lat: 51.54795, Lon: -0.18049, Modes: []string{"bus"}},
	{ID: "910GSTPXBOX", Name: "London St Pancras International Rail Station", ICS: "1005743", Lat: 51.5320, Lon: -0.1268, Modes: []string{"national-rail"}, lines: []string{"thameslink"}},
}

// point is an address or postcode the planner can locate.
type point struct {
	Name     string
	Lat, Lon float64
}

// backend serves one scenario's recordings by request path. Feeds a
// scenario says nothing about answer with the same recorded noise.
type backend struct {
	scenario Scenario
}

func (b backend) RoundTrip(req *http.Request) (*http.Response, error) {
	code, body, err := b.serve(req)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(body)), Header: http.Header{}, Request: req}, nil
}

func fixture(name string) (int, []byte, error) {
	for _, dir := range fixtureDirs {
		if raw, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			return http.StatusOK, raw, nil
		}
	}
	return 0, nil, fmt.Errorf("no fixture %s: run from the eval directory", name)
}

func encoded(value any) (int, []byte, error) {
	raw, err := json.Marshal(value)
	return http.StatusOK, raw, err
}

func (b backend) serve(req *http.Request) (int, []byte, error) {
	path := req.URL.Path
	notFound := func() (int, []byte, error) { return http.StatusNotFound, nil, nil }
	switch {
	case strings.HasPrefix(path, "/Journey/JourneyResults/"):
		return b.journey(req)
	case strings.HasPrefix(path, "/StopPoint/Search/"):
		return encoded(map[string]any{"matches": search(strings.TrimPrefix(path, "/StopPoint/Search/"))})
	case path == "/status/yellowbannermessages":
		return fixture("yellowbanner.json")
	case strings.HasPrefix(path, "/Line/Mode/") && strings.HasSuffix(path, "/Status"):
		return b.status(nil, strings.Split(strings.TrimSuffix(strings.TrimPrefix(path, "/Line/Mode/"), "/Status"), ","))
	case strings.HasPrefix(path, "/Line/") && strings.Contains(path, "/Status"):
		ids, _, _ := strings.Cut(strings.TrimPrefix(path, "/Line/"), "/Status")
		return b.status(strings.Split(ids, ","), nil)
	case strings.HasPrefix(path, "/Line/133/Route/Sequence/outbound"):
		return fixture("route_seq_133_outbound.trimmed.json")
	case path == "/stationdata/tfl-stationdata-detailed.zip":
		return fixture("tfl-stationdata-detailed.zip")
	case path == "/BikePoint":
		return fixture("bikepoint.json")
	case path == "/crowding/940GZZLUKSX":
		return fixture("crowd_typ_kx_all_days.json")
	case path == "/crowding/940GZZLUKSX/Live":
		return fixture("crowd_live_kx.json")
	case strings.HasPrefix(path, "/crowding/") && strings.HasSuffix(path, "/Live"):
		return encoded(map[string]any{"dataAvailable": false})
	case strings.HasPrefix(path, "/crowding/"):
		return encoded(map[string]any{"isFound": false})
	case strings.Contains(path, "/Disruptions/Lifts/v2"):
		return fixture("lifts_v2.json")
	case strings.Contains(path, "/Disruptions/Lifts"):
		return fixture("lifts_v1.json")
	case strings.Contains(path, "/Mode/bus/Disruption"):
		return fixture("stop_disr_bus.trimmed.json")
	case strings.HasPrefix(path, "/StopPoint/") && strings.HasSuffix(path, "/Disruption"):
		return notices(strings.TrimSuffix(strings.TrimPrefix(path, "/StopPoint/"), "/Disruption"))
	case strings.HasPrefix(path, "/Road/"):
		return fixture("road_disruption_all.trimmed.json")
	case path == "/StopPoint/940GZZLUKSX/Arrivals":
		return fixture("arr_tube_kx.json")
	case path == "/Line/northern/Arrivals/940GZZLUKSX":
		return fixture("arr_line_northern_kx.json")
	case strings.Contains(path, "/Arrivals"):
		return encoded([]any{})
	case path == "/StopPoint/490G000549":
		return fixture("stop_bus_pair_490G000549.json")
	case strings.HasPrefix(path, "/StopPoint/"):
		return records(strings.TrimPrefix(path, "/StopPoint/"))
	default:
		return notFound()
	}
}

// resolveAnchor is where the server plans to when it only wants to locate
// a place.
const resolveAnchor = "940GZZLUKSX"

// journey locates the scenario's addresses and answers every real plan with
// its recording.
func (b backend) journey(req *http.Request) (int, []byte, error) {
	from, to, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/Journey/JourneyResults/"), "/to/")
	if to == resolveAnchor && req.URL.RawQuery == "" {
		for key, at := range b.scenario.Addresses {
			if strings.Contains(strings.ToUpper(from), strings.ToUpper(key)) {
				departure := map[string]any{"commonName": at.Name, "lat": at.Lat, "lon": at.Lon}
				return encoded(map[string]any{"journeys": []any{map[string]any{"legs": []any{map[string]any{"departurePoint": departure}}}}})
			}
		}
		return http.StatusNotFound, nil, nil
	}
	if b.scenario.Journey == "" && b.scenario.JourneyInterchange == "" {
		return http.StatusNotFound, nil, nil
	}
	if strings.Contains(req.URL.RawQuery, "journeyPreference=LeastInterchange") && b.scenario.JourneyInterchange != "" {
		return fixture(b.scenario.JourneyInterchange)
	}
	if b.scenario.Journey == "" {
		return fixture(b.scenario.JourneyInterchange)
	}
	return fixture(b.scenario.Journey)
}

// search matches every word of a query against the station names.
func search(query string) []stop {
	words := func(s string) []string {
		fields := strings.FieldsFunc(strings.ToLower(strings.ReplaceAll(s, "'", "")), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		return slices.DeleteFunc(fields, func(w string) bool {
			return slices.Contains([]string{"station", "underground", "rail", "london", "tube", "and", "line"}, w)
		})
	}
	matches := []stop{}
	wanted := words(query)
	for _, s := range stops {
		name := words(s.Name)
		if len(wanted) > 0 && !slices.ContainsFunc(wanted, func(w string) bool { return !slices.Contains(name, w) }) {
			matches = append(matches, s)
		}
	}
	return matches
}

// records answers one stop record, or a list for a batch of ids.
func records(ids string) (int, []byte, error) {
	var found []map[string]any
	for id := range strings.SplitSeq(ids, ",") {
		if at := slices.IndexFunc(stops, func(s stop) bool { return s.ID == id }); at >= 0 {
			s := stops[at]
			lines := []map[string]string{}
			for _, line := range s.lines {
				lines = append(lines, map[string]string{"id": line})
			}
			found = append(found, map[string]any{
				"id": s.ID, "commonName": s.Name, "icsCode": s.ICS, "lat": s.Lat, "lon": s.Lon, "modes": s.Modes, "lines": lines,
			})
		}
	}
	switch {
	case len(found) == 0:
		return http.StatusNotFound, nil, nil
	case !strings.Contains(ids, ","):
		return encoded(found[0])
	default:
		return encoded(found)
	}
}

// railLines are the lines a mode status lists, by mode.
var railLines = map[string][]string{
	"tube":           {"bakerloo", "central", "circle", "district", "hammersmith-city", "jubilee", "metropolitan", "northern", "piccadilly", "victoria", "waterloo-city"},
	"overground":     {"liberty", "lioness", "mildmay", "suffragette", "weaver", "windrush"},
	"elizabeth-line": {"elizabeth"},
	"dlr":            {"dlr"},
	"tram":           {"tram"},
}

// status answers the lines asked for, by id or mode, with the scenario's
// recorded entries and a good service for every line it has none for.
func (b backend) status(ids, modes []string) (int, []byte, error) {
	var recorded []map[string]any
	if b.scenario.Status != "" {
		_, raw, err := fixture(b.scenario.Status)
		if err != nil {
			return 0, nil, err
		}
		if err := json.Unmarshal(raw, &recorded); err != nil {
			return 0, nil, fmt.Errorf("status fixture: %w", err)
		}
	}
	for _, mode := range modes {
		ids = append(ids, railLines[mode]...)
	}
	found := []map[string]any{}
	for _, id := range ids {
		at := slices.IndexFunc(recorded, func(line map[string]any) bool { return line["id"] == id })
		if at >= 0 {
			found = append(found, recorded[at])
			continue
		}
		mode := "bus"
		for name, lines := range railLines {
			if slices.Contains(lines, id) {
				mode = name
			}
		}
		found = append(found, map[string]any{
			"id": id, "name": id, "modeName": mode,
			"lineStatuses": []any{map[string]any{"statusSeverity": 10, "statusSeverityDescription": "Good Service"}},
		})
	}
	return encoded(found)
}

// notices keeps the recorded station notices of the stops asked for.
func notices(ids string) (int, []byte, error) {
	_, raw, err := fixture("stop_disr_rail.json")
	if err != nil {
		return 0, nil, err
	}
	var all []map[string]any
	if err := json.Unmarshal(raw, &all); err != nil {
		return 0, nil, fmt.Errorf("notice fixture: %w", err)
	}
	asked := strings.Split(ids, ",")
	return encoded(slices.DeleteFunc(all, func(notice map[string]any) bool {
		atco, _ := notice["atcoCode"].(string)
		station, _ := notice["stationAtcoCode"].(string)
		return !slices.Contains(asked, atco) && !slices.Contains(asked, station)
	}))
}
