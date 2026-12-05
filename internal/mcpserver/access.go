package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/plan"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

const (
	// accessValidMin matches the crowding reading, the quickest to change.
	accessValidMin = 5
	// maxCrowded bounds the crowding readings for one interchange.
	maxCrowded = 3
	maxNotices = 6
	noticeText = 400
)

type accessInput struct {
	Station string `json:"station" jsonschema:"station id from find_places"`
}

type stationRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type lineAccess struct {
	Line  string `json:"line"`
	Level string `json:"level"`
}

type stepFree struct {
	Level       string       `json:"level" jsonschema:"now, from the street: step_free_to_train, step_free_to_platform, partial, none or unknown"`
	NormalLevel string       `json:"normal_level,omitempty" jsonschema:"the level with every lift working, when today differs"`
	Lines       []lineAccess `json:"lines"`
}

type stationNotice struct {
	Severity string `json:"severity"`
	Type     string `json:"type,omitempty"`
	Text     string `json:"text"`
	From     string `json:"from"`
	To       string `json:"to"`
}

type boardingPoint struct {
	Line       string `json:"line"`
	Towards    string `json:"towards,omitempty"`
	Where      string `json:"where" jsonschema:"car and door with level access to the platform"`
	ManualRamp bool   `json:"manual_ramp,omitzero"`
}

type crowdLevel struct {
	ID      string `json:"id"`
	Live    *int   `json:"live_percent,omitempty" jsonschema:"percent of the station's usual busiest, read in the last minutes"`
	Typical *int   `json:"typical_percent,omitempty" jsonschema:"the same for this weekday and quarter hour"`
}

type accessOutput struct {
	envelope
	Station            stationRef      `json:"station"`
	StepFree           stepFree        `json:"step_free"`
	LiftsOut           []string        `json:"lifts_out"`
	LiftsUnavailable   bool            `json:"lifts_unavailable,omitzero" jsonschema:"lift faults could not be read"`
	Notices            []stationNotice `json:"notices"`
	NoticesUnavailable bool            `json:"notices_unavailable,omitzero" jsonschema:"closures and notices could not be read"`
	LevelBoarding      []boardingPoint `json:"level_boarding,omitempty"`
	Crowding           []crowdLevel    `json:"crowding,omitempty"`
	Note               string          `json:"note,omitempty"`
}

func (t *tools) getStationAccess(ctx context.Context, _ *mcp.CallToolRequest, in accessInput) (*mcp.CallToolResult, accessOutput, error) {
	var none accessOutput
	id := strings.TrimSpace(in.Station)
	if id == "" {
		return nil, none, errors.New("station is empty: give a station id from find_places")
	}
	data, err := t.stations.Load(ctx)
	if err != nil {
		return nil, none, errors.New("station data is unavailable: retry in a minute")
	}
	station, ok := data.Station(id)
	if !ok {
		return nil, none, fmt.Errorf("no station %q: give a station id from find_places (bus stops have no step-free record)", id)
	}

	reading, used := tfl.WithFreshness(ctx)
	out := accessOutput{
		Station:  stationRef{ID: station.ID, Name: station.Name},
		LiftsOut: []string{},
		Notices:  []stationNotice{},
	}
	broken := t.liftsOut(reading, data, station, &out)
	out.StepFree = stepFreeOf(data, station, broken)
	t.stationNotices(reading, station, &out)
	for _, row := range data.LevelBoarding(station) {
		point := boardingPoint{Line: row.Line, Towards: row.Towards, Where: row.Location, ManualRamp: row.ManualRamp}
		if !slices.Contains(out.LevelBoarding, point) {
			out.LevelBoarding = append(out.LevelBoarding, point)
		}
	}
	out.Crowding = t.crowding(reading, station)
	out.envelope = t.envelopeFor(used, plan.ConfidenceLive, accessValidMin, false)
	return nil, out, nil
}

// liftsOut lists the station's lift faults and returns the lifts they name.
func (t *tools) liftsOut(ctx context.Context, data *ref.StationData, station ref.Station, out *accessOutput) []string {
	outages, err := issues.FetchLiftOutages(ctx, t.cfg.Client)
	if err != nil {
		out.LiftsUnavailable = true
		out.Note = "Lift faults could not be read: the step-free level is what the station has with every lift working. Check again before relying on it."
		return nil
	}
	var broken []string
	known := data.Lifts(station.ID)
	for _, outage := range outages {
		if data.Hub(outage.Station) != station.ID {
			continue
		}
		unplaced := func(id string) bool {
			return !slices.ContainsFunc(known, func(lift ref.Lift) bool { return lift.ID == id })
		}
		if len(outage.LiftIDs) == 0 || slices.ContainsFunc(outage.LiftIDs, unplaced) {
			out.Note = "A reported lift fault could not be matched to the station's lifts: the step-free level may not allow for it."
		}
		broken = append(broken, outage.LiftIDs...)
		if !slices.Contains(out.LiftsOut, outage.Message) {
			out.LiftsOut = append(out.LiftsOut, outage.Message)
		}
	}
	return broken
}

func stepFreeOf(data *ref.StationData, station ref.Station, broken []string) stepFree {
	now := data.StepFree(station, broken)
	out := stepFree{Level: ref.OverallStepFree(now), Lines: []lineAccess{}}
	if normal := ref.OverallStepFree(data.StepFree(station, nil)); normal != out.Level {
		out.NormalLevel = normal
	}
	for _, line := range station.Lines {
		out.Lines = append(out.Lines, lineAccess{Line: line, Level: now[line]})
	}
	return out
}

// stationNotices adds the closures and notices in force or still to come.
func (t *tools) stationNotices(ctx context.Context, station ref.Station, out *accessOutput) {
	disruptions, err := issues.FetchStationDisruptions(ctx, t.cfg.Client, station.StopAreas)
	if err != nil {
		out.NoticesUnavailable = true
		return
	}
	now := t.cfg.Now()
	var told []string
	for _, notice := range disruptions {
		if notice.Validity.End.Before(now) || slices.Contains(told, notice.Description) {
			continue
		}
		told = append(told, notice.Description)
		out.Notices = append(out.Notices, stationNotice{
			Severity: string(issues.StationSeverity(notice.Type)),
			Type:     notice.Type,
			Text:     cut(notice.Description, noticeText),
			From:     londonNow(notice.Validity.Start),
			To:       londonNow(notice.Validity.End),
		})
	}
	slices.SortStableFunc(out.Notices, func(a, b stationNotice) int {
		return cmp.Compare(severityRank(a.Severity), severityRank(b.Severity))
	})
	// ponytail: the least severe notices past maxNotices are dropped without
	// saying so; count them in the answer if a station ever has that many.
	out.Notices = out.Notices[:min(maxNotices, len(out.Notices))]
}

// crowding reads how busy the station's platforms are. Only some stations
// have readings, so an absent or failed one is simply left out.
func (t *tools) crowding(ctx context.Context, station ref.Station) []crowdLevel {
	var out []crowdLevel
	read := 0
	for _, id := range station.StopAreas {
		// The metro and Elizabeth line stop areas are the ones counted.
		if !strings.HasPrefix(id, "940GZZLU") && !slices.Contains(station.AreaLines[id], "elizabeth") || read == maxCrowded {
			continue
		}
		read++
		level := crowdLevel{ID: id}
		if value, ok, err := t.crowd.Live(ctx, id); err == nil && ok {
			level.Live = new(percent(value))
		}
		if typical, err := issues.FetchTypical(ctx, t.cfg.Client, id); err == nil {
			if value, ok := issues.TypicalAt(typical, t.cfg.Now()); ok {
				level.Typical = new(percent(value))
			}
		}
		if level.Live != nil || level.Typical != nil {
			out = append(out, level)
		}
	}
	return out
}

func percent(share float64) int { return int(share*100 + 0.5) }
