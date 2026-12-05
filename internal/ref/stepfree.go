package ref

import (
	"slices"
	"strings"
)

// Station is one station or interchange: its hub id, name, and the stop
// areas and lines that have platforms there.
type Station struct {
	ID        string
	Name      string
	StopAreas []string
	Lines     []string
	// AreaLines is the lines with platforms in each stop area.
	AreaLines map[string][]string
	outside   []string
}

// point is one walkable area of a station.
type point struct {
	hub  string
	name string
}

// Step-free levels, from the street: into the train, as far as the
// platform, only some of a line's platforms, no way, or not recorded.
const (
	StepFreeToTrain    = "step_free_to_train"
	StepFreeToPlatform = "step_free_to_platform"
	StepFreePartial    = "partial"
	StepFreeNone       = "none"
	StepFreeUnknown    = "unknown"
)

// addStepFree reads station names and the step-free links. The area and
// path tables are optional: without them every level is unknown.
func (s *StationData) addStepFree(tables map[string][]map[string]string, hubOf func(string) string) {
	for _, row := range tables["Stations.csv"] {
		hub := hubOf(row["UniqueId"])
		station := s.stations[hub]
		if station == nil {
			station = &Station{ID: hub, AreaLines: map[string][]string{}}
			s.stations[hub] = station
		}
		// The interchange's own row names it better than a member's.
		if station.Name == "" || row["UniqueId"] == hub {
			station.Name = row["Name"]
		}
		if outside := row["OutsideStationUniqueId"]; outside != "" {
			station.outside = append(station.outside, outside)
		}
	}
	for _, row := range s.accessRows {
		station := s.stations[row.Hub]
		if station == nil {
			continue
		}
		if row.StopArea != "" {
			if !slices.Contains(station.StopAreas, row.StopArea) {
				station.StopAreas = append(station.StopAreas, row.StopArea)
			}
			if !slices.Contains(station.AreaLines[row.StopArea], row.Line) {
				station.AreaLines[row.StopArea] = append(station.AreaLines[row.StopArea], row.Line)
			}
		}
		if row.Line != "" && !slices.Contains(station.Lines, row.Line) {
			station.Lines = append(station.Lines, row.Line)
		}
	}
	for _, station := range s.stations {
		slices.Sort(station.StopAreas)
		slices.Sort(station.Lines)
	}
	for _, row := range tables["StationPoints.csv"] {
		s.points[row["UniqueId"]] = point{hub: hubOf(row["StationUniqueId"]), name: row["AreaName"]}
	}
	for _, table := range []string{"SameLevelPaths.csv", "RampRoutes.csv"} {
		for _, row := range tables[table] {
			from, to := row["From"], row["To"]
			s.paths[from] = append(s.paths[from], to)
			s.paths[to] = append(s.paths[to], from)
		}
	}
}

// Station returns the station holding a hub id, station or stop area
// NaPTAN, or platform code.
func (s *StationData) Station(id string) (Station, bool) {
	station, ok := s.stations[s.Hub(id)]
	if !ok {
		return Station{}, false
	}
	return *station, true
}

// LevelBoarding returns the station's platform rows that say where the
// level access to the train is.
func (s *StationData) LevelBoarding(station Station) []LevelAccess {
	var out []LevelAccess
	for _, row := range s.accessRows {
		if row.Hub == station.ID && row.Location != "" {
			out = append(out, row)
		}
	}
	return out
}

// StepFree returns each line's step-free level at the station with the
// named lifts out of use. It walks the station's step-free links from the
// street and sees which of the line's platform areas can be reached.
// Platform areas are only known by naming convention, so a line whose areas
// cannot be told apart is unknown, never step-free and never not.
func (s *StationData) StepFree(station Station, brokenLifts []string) map[string]string {
	reached := s.walk(station, brokenLifts)
	out := map[string]string{}
	for _, line := range station.Lines {
		platforms := s.platformAreas(station, line)
		found := 0
		for _, id := range platforms {
			if reached[id] {
				found++
			}
		}
		switch {
		case len(platforms) == 0:
			out[line] = StepFreeUnknown
		case found == 0:
			out[line] = StepFreeNone
		case found < len(platforms):
			out[line] = StepFreePartial
		case s.levelOntoTrain(station, line):
			out[line] = StepFreeToTrain
		default:
			out[line] = StepFreeToPlatform
		}
	}
	return out
}

// walk returns every area reachable from the street without a step.
func (s *StationData) walk(station Station, brokenLifts []string) map[string]bool {
	lifted := map[string][]string{}
	for _, lift := range s.liftsByHub[station.ID] {
		if slices.Contains(brokenLifts, lift.ID) {
			continue
		}
		for _, area := range lift.Areas {
			lifted[area] = append(lifted[area], lift.Areas...)
		}
	}
	reached := map[string]bool{}
	todo := slices.Clone(station.outside)
	for len(todo) > 0 {
		area := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, links := range [][]string{s.paths[area], lifted[area]} {
			for _, next := range links {
				if !reached[next] {
					reached[next] = true
					todo = append(todo, next)
				}
			}
		}
	}
	return reached
}

// overground lines share their platform area labels with national rail.
var overground = []string{"liberty", "lioness", "mildmay", "suffragette", "weaver", "windrush"}

// platformAreas lists the station's platform areas for the line. Shared
// platforms are often named for one of their lines only, so a line with no
// areas of its own takes those of the lines it shares every platform with.
func (s *StationData) platformAreas(station Station, line string) []string {
	if own := s.namedAreas(station, platformCodes(line)); len(own) > 0 {
		return own
	}
	var codes []string
	for _, other := range station.Lines {
		if other != line && s.sharesPlatforms(station, line, other) {
			codes = append(codes, platformCodes(other)...)
		}
	}
	return s.namedAreas(station, codes)
}

// platformCodes are the area label prefixes naming a line's platforms.
func platformCodes(line string) []string {
	if slices.Contains(overground, line) {
		return []string{"RPL"}
	}
	return lineCodes(line)
}

// sharesPlatforms reports whether other calls at every platform of line.
func (s *StationData) sharesPlatforms(station Station, line, other string) bool {
	onOther := map[string]bool{}
	for _, row := range s.accessRows {
		if row.Hub == station.ID && row.Line == other {
			onOther[row.PlatformID] = true
		}
	}
	return !slices.ContainsFunc(s.accessRows, func(row LevelAccess) bool {
		return row.Hub == station.ID && row.Line == line && !onOther[row.PlatformID]
	})
}

// namedAreas lists the station's areas labelled with one of codes. Where
// some of them name a direction, those are the platforms and the rest are
// passages.
func (s *StationData) namedAreas(station Station, codes []string) []string {
	var named, directed []string
	for id, area := range s.points {
		if area.hub != station.ID {
			continue
		}
		label := strings.ToUpper(strings.ReplaceAll(area.name, " ", ""))
		// "MET" and "METRO" label station buildings, not the Metropolitan line.
		if compassLabels[label] || label == "MET" || label == "METRO" || !slices.ContainsFunc(codes, func(code string) bool { return strings.HasPrefix(label, code) }) {
			continue
		}
		named = append(named, id)
		if slices.ContainsFunc([]string{"NB", "SB", "EB", "WB"}, func(way string) bool { return strings.HasSuffix(label, way) }) {
			directed = append(directed, id)
		}
	}
	if len(directed) > 0 {
		return directed
	}
	return named
}

// levelOntoTrain reports whether every platform of the line has level
// access or a staff ramp onto the train.
func (s *StationData) levelOntoTrain(station Station, line string) bool {
	return !slices.ContainsFunc(s.accessRows, func(row LevelAccess) bool {
		return row.Hub == station.ID && row.Line == line && !row.Designated && !row.ManualRamp
	})
}

// OverallStepFree sums the lines' levels up for the whole station. National
// rail platforms are not mapped, so they are left to their own line entry.
func OverallStepFree(lines map[string]string) string {
	count := map[string]int{}
	total := 0
	for line, level := range lines {
		if line != "national-rail" {
			count[level]++
			total++
		}
	}
	stepFree := count[StepFreeToTrain] + count[StepFreeToPlatform] + count[StepFreePartial]
	switch {
	case total == 0:
		return StepFreeUnknown
	case count[StepFreeToTrain] == total:
		return StepFreeToTrain
	case count[StepFreeToTrain]+count[StepFreeToPlatform] == total:
		return StepFreeToPlatform
	case count[StepFreeNone] == total:
		return StepFreeNone
	case stepFree > 0:
		return StepFreePartial
	default:
		return StepFreeUnknown
	}
}
