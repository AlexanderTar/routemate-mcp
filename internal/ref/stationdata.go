package ref

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// StationDataPath is the backend path of the station data zip.
const StationDataPath = "/stationdata/tfl-stationdata-detailed.zip"

// StationData is the parsed station data zip: station identity, lift
// areas and level-access rows keyed for the issue joiners.
type StationData struct {
	hubByStation map[string]string
	// byName maps a normalised station name to its hub id, so a leg end
	// given as a name can be placed on a branch sequence.
	byName     map[string]string
	liftsByHub map[string][]Lift
	accessRows []LevelAccess
	// stations is keyed by hub id; points and paths are the walkable areas
	// and the step-free (same level or ramp) links between them.
	stations map[string]*Station
	points   map[string]point
	paths    map[string][]string
	lines    []string
}

// Lift is one lift at a station with every area code it serves.
type Lift struct {
	Station string
	ID      string
	Areas   []string
}

// LevelAccess is one PlatformServices row: step-free boarding detail for
// a platform on a line.
type LevelAccess struct {
	PlatformID string
	Hub        string
	StopArea   string
	Line       string
	Towards    string
	Location   string
	Designated bool
	ManualRamp bool
}

// ParseStationData parses the station data zip.
func ParseStationData(zipBytes []byte) (*StationData, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("ref: station data zip: %w", err)
	}
	tables := map[string][]map[string]string{}
	for _, f := range zr.File {
		if !strings.HasSuffix(f.Name, ".csv") {
			continue
		}
		rows, err := readCSV(f)
		if err != nil {
			return nil, fmt.Errorf("ref: station data %s: %w", f.Name, err)
		}
		tables[f.Name] = rows
	}
	for _, need := range []string{"Stations.csv", "Platforms.csv", "PlatformServices.csv", "Lifts.csv"} {
		if _, ok := tables[need]; !ok {
			return nil, fmt.Errorf("ref: station data zip: missing %s", need)
		}
	}

	data := &StationData{
		hubByStation: map[string]string{},
		byName:       map[string]string{},
		liftsByHub:   map[string][]Lift{},
		stations:     map[string]*Station{},
		points:       map[string]point{},
		paths:        map[string][]string{},
	}
	for _, row := range tables["Stations.csv"] {
		hub := row["HubNaptanCode"]
		if hub == "" {
			hub = row["UniqueId"]
		}
		data.hubByStation[row["UniqueId"]] = hub
		if name := normalizeStationName(row["Name"]); name != "" {
			if _, taken := data.byName[name]; !taken {
				data.byName[name] = hub
			}
		}
	}
	platformStation := map[string]string{}
	for _, row := range tables["Platforms.csv"] {
		platformStation[row["UniqueId"]] = row["StationUniqueId"]
	}
	hubOf := func(station string) string {
		if hub, ok := data.hubByStation[station]; ok {
			return hub
		}
		return station
	}
	for _, row := range tables["PlatformServices.csv"] {
		station, ok := platformStation[row["PlatformUniqueId"]]
		if !ok {
			continue
		}
		hub := hubOf(station)
		if _, taken := data.hubByStation[row["StopAreaNaptanCode"]]; !taken {
			data.hubByStation[row["StopAreaNaptanCode"]] = hub
		}
		data.accessRows = append(data.accessRows, LevelAccess{
			PlatformID: row["PlatformUniqueId"],
			Hub:        hub,
			StopArea:   row["StopAreaNaptanCode"],
			Line:       row["Line"],
			Towards:    row["DirectionTowards"],
			Location:   row["LocationOfLevelAccess"],
			Designated: strings.EqualFold(row["DesignatedLevelAccessPoint"], "true"),
			ManualRamp: strings.EqualFold(row["LevelAccessByManualRamp"], "true"),
		})
	}
	for _, row := range tables["Platforms.csv"] {
		// A platform id names its platform, not the station: map it to
		// the platform's hub the way a platform code maps.
		if id := row["UniqueId"]; id != "" {
			if _, taken := data.hubByStation[id]; !taken {
				data.hubByStation[id] = hubOf(row["StationUniqueId"])
			}
		}
		if row["PlatformNaptanCode"] == "" {
			continue
		}
		if _, taken := data.hubByStation[row["PlatformNaptanCode"]]; !taken {
			data.hubByStation[row["PlatformNaptanCode"]] = hubOf(row["StationUniqueId"])
		}
	}
	for _, row := range tables["Lifts.csv"] {
		hub := hubOf(row["StationUniqueId"])
		data.liftsByHub[hub] = append(data.liftsByHub[hub], Lift{
			Station: row["StationUniqueId"],
			ID:      row["LiftUniqueId"],
			Areas: splitAreas(
				row["FromAreas"],
				row["IntermediateAreas"],
				row["IntermediateAreas2"],
				row["ToAreas"],
			),
		})
	}
	data.addStepFree(tables, hubOf)
	// Optional: without it no line names are offered.
	for _, row := range tables["ModesAndLines.csv"] {
		if line := row["Name"]; line != "" {
			data.lines = append(data.lines, line)
		}
	}
	slices.Sort(data.lines)
	return data, nil
}

// readCSV reads a zip CSV into maps keyed by the header names.
func readCSV(f *zip.File) ([]map[string]string, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	raw, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	records, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("no header row")
	}
	rows := make([]map[string]string, 0, len(records)-1)
	for _, record := range records[1:] {
		row := make(map[string]string, len(records[0]))
		for i, name := range records[0] {
			if i < len(record) {
				row[name] = record[i]
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// splitAreas merges pipe-joined area columns into one code list.
func splitAreas(columns ...string) []string {
	var out []string
	for _, col := range columns {
		for area := range strings.SplitSeq(col, "|") {
			if area = strings.TrimSpace(area); area != "" {
				out = append(out, area)
			}
		}
	}
	return out
}

// Hub maps a station NaPTAN, platform code or platform id, or hub id to
// its hub station id. Plain stations map to themselves; unknown ids come
// back unchanged so a caller comparing two raw ids still matches them.
func (s *StationData) Hub(naptan string) string {
	if hub, ok := s.hubByStation[naptan]; ok {
		return hub
	}
	return naptan
}

// normalizeStationName lower-cases and trims a station name for lookup.
func normalizeStationName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// HubForName maps a station name to its hub id, for placing a leg end
// given as a name. The second value reports whether the name is known.
func (s *StationData) HubForName(name string) (string, bool) {
	hub, ok := s.byName[normalizeStationName(name)]
	return hub, ok
}

// StationNames lists every station's name, sorted, each once.
func (s *StationData) StationNames() []string {
	names := make([]string, 0, len(s.stations))
	for _, station := range s.stations {
		if station.Name != "" {
			names = append(names, station.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// LineNames lists the line ids the data covers, sorted.
func (s *StationData) LineNames() []string { return slices.Clone(s.lines) }

// Lifts returns the lifts at the station for a NaPTAN, platform code or
// hub id, or nil when the station has none.
func (s *StationData) Lifts(station string) []Lift {
	return s.liftsByHub[s.Hub(station)]
}

// LiftServesLine reports whether the lift's area codes name the line's
// platforms. Area codes follow no published table, only the naming
// convention seen in the data (JubEB for the Jubilee line, EL EB for
// Elizabeth, DLR M for the Docklands line), so this is a documented
// heuristic the lift joiner shares: lifts whose areas name no line match
// none.
func LiftServesLine(lift Lift, line string) bool {
	codes := lineCodes(line)
	if len(codes) == 0 {
		return false
	}
	for _, area := range lift.Areas {
		segment := strings.ToUpper(strings.ReplaceAll(areaSegment(area), " ", ""))
		if compassLabels[segment] {
			continue
		}
		for _, code := range codes {
			if strings.HasPrefix(segment, code) {
				return true
			}
		}
	}
	return false
}

// lineCodes maps a line id to the area-segment prefixes naming its platforms
// in the feed, sampled from the station data zip. Lines with no line-specific
// labels (overground, bus, river, cable) match nothing.
func lineCodes(line string) []string {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "bakerloo":
		return []string{"BAK"}
	case "central":
		return []string{"CEN"}
	case "circle":
		return []string{"CIR"}
	case "district":
		return []string{"DIS"}
	case "hammersmith-city":
		return []string{"HAM"}
	case "jubilee":
		return []string{"JUB"}
	case "metropolitan":
		return []string{"MET"}
	case "northern":
		return []string{"NOR"}
	case "piccadilly":
		return []string{"PIC"}
	case "victoria":
		return []string{"VIC"}
	case "waterloo-city":
		return []string{"WAT"}
	case "dlr":
		return []string{"DLR"}
	case "elizabeth":
		return []string{"EL"}
	case "tram":
		return []string{"TRAM"}
	default:
		return nil
	}
}

// compassLabels are generic area words, never line names: NORTH starts with
// the Northern code but names a direction, so it must not match.
var compassLabels = map[string]bool{
	"NORTH": true,
	"SOUTH": true,
	"EAST":  true,
	"WEST":  true,
}

// areaSegment extracts the label part of an area code: the segment before a
// trailing level number (HUBXYZ-1000038-JubEB-5 gives JubEB).
func areaSegment(area string) string {
	parts := strings.Split(area, "-")
	last := strings.TrimSpace(parts[len(parts)-1])
	if len(parts) >= 2 && isDigits(last) {
		return strings.TrimSpace(parts[len(parts)-2])
	}
	return last
}

// isDigits reports whether s is a non-empty run of ASCII digits.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// LevelAccess returns the level-access rows for a stop area on a line.
func (s *StationData) LevelAccess(stopArea, line string) []LevelAccess {
	var out []LevelAccess
	for _, row := range s.accessRows {
		if row.StopArea == stopArea && row.Line == line {
			out = append(out, row)
		}
	}
	return out
}

// refreshInterval bounds how often the loader revalidates the zip.
const refreshInterval = 24 * time.Hour

// Loader fetches and parses the station data zip, revalidating at most
// daily; the client's ETag handling turns the revalidation into a cheap
// conditional request when the feed is unchanged.
type Loader struct {
	client *tfl.Client
	clock  tfl.Clock

	mu       sync.Mutex
	loadedAt time.Time
	data     *StationData
}

// NewStationLoader returns a Loader over client with clock for tests.
func NewStationLoader(client *tfl.Client, clock tfl.Clock) *Loader {
	return &Loader{client: client, clock: clock}
}

// Load returns the station data, refreshing it when older than a day.
func (l *Loader) Load(ctx context.Context) (*StationData, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.data != nil && l.clock.Now().Sub(l.loadedAt) < refreshInterval {
		return l.data, nil
	}
	resp, err := l.client.Get(ctx, StationDataPath)
	if err != nil {
		return nil, fmt.Errorf("ref: station data: %w", err)
	}
	data, err := ParseStationData(resp.Body)
	if err != nil {
		return nil, err
	}
	l.data, l.loadedAt = data, resp.RetrievedAt
	return data, nil
}
