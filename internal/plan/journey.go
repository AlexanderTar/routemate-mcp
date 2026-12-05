package plan

import (
	"fmt"
	"strings"
	"time"

	json "encoding/json/v2"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// Timetable modes carry scheduled times rather than live predictions.
var timetableModes = map[string]bool{
	"national-rail": true,
	"cable-car":     true,
}

// Leg is one parsed journey leg: the join keys, the time on it, and the
// issues attached from every feed.
type Leg struct {
	Mode          string
	Line          string
	Direction     string
	BoardingStop  string
	AlightingStop string
	// From and To are the departure and arrival station ids. Street
	// addresses and docking stations have none.
	From           string
	To             string
	Stops          []string
	Start          time.Time
	End            time.Time
	ScheduledStart time.Time
	ScheduledEnd   time.Time
	// Timetable marks legs whose times are scheduled, not live.
	Timetable bool
	// StatusUnknown marks legs whose live status the backend cannot report.
	StatusUnknown bool
	// Path is the raw leg polyline for road matching.
	Path string
	// DurationMin is the backend's leg time in minutes.
	DurationMin int
	Issues      []issues.Issue
}

// Option is one planned route: legs in travel order with the backend's
// fare, when it quoted one.
type Option struct {
	Depart time.Time
	Arrive time.Time
	Legs   []Leg
	// Fare is the quoted pence, nil when the backend omitted it.
	Fare *int
	// OutsideWindow marks a closest fallback shown when nothing fits.
	OutsideWindow bool
	Blocked       bool
}

// Result is one planned trip: the options plus the echo of the request.
type Result struct {
	Options []Option
	// Notes explains closures the planner routed around without saying.
	Notes []issues.Issue
	// Degraded names the issue feeds that failed during enrichment, so
	// the caller can tell "no issues" from "no data".
	Degraded []string
	Notice   string
	Applied  Applied
}

// journeyPayload mirrors the backend journey response; only the fields the
// planner and the joins read are kept.
type journeyPayload struct {
	Journeys []struct {
		StartDateTime   string `json:"startDateTime"`
		ArrivalDateTime string `json:"arrivalDateTime"`
		Fare            *struct {
			TotalCost int `json:"totalCost"`
		} `json:"fare"`
		Legs []legPayload `json:"legs"`
	} `json:"journeys"`
}

type legPayload struct {
	Mode struct {
		ID string `json:"id"`
	} `json:"mode"`
	RouteOptions []struct {
		LineIdentifier struct {
			ID string `json:"id"`
		} `json:"lineIdentifier"`
		Direction string `json:"direction"`
	} `json:"routeOptions"`
	DepartureTime          string      `json:"departureTime"`
	ArrivalTime            string      `json:"arrivalTime"`
	Duration               int         `json:"duration"`
	ScheduledDepartureTime string      `json:"scheduledDepartureTime"`
	ScheduledArrivalTime   string      `json:"scheduledArrivalTime"`
	DeparturePoint         stopPayload `json:"departurePoint"`
	ArrivalPoint           stopPayload `json:"arrivalPoint"`
	Path                   struct {
		LineString string `json:"lineString"`
		StopPoints []struct {
			ID string `json:"id"`
		} `json:"stopPoints"`
	} `json:"path"`
}

type stopPayload struct {
	NaptanID         string `json:"naptanId"`
	IndividualStopID string `json:"individualStopId"`
	CommonName       string `json:"commonName"`
}

// parseJourneyResults turns one backend journey response into options.
// Legs on modes without live times keep their scheduled times and are
// marked unknown rather than reported as live.
func parseJourneyResults(body []byte) ([]Option, error) {
	var payload journeyPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("plan: journey results: %w", err)
	}
	options := make([]Option, 0, len(payload.Journeys))
	for _, journey := range payload.Journeys {
		depart, err := ref.ParseLegTime(journey.StartDateTime)
		if err != nil {
			return nil, fmt.Errorf("plan: journey results: %w", err)
		}
		arrive, err := ref.ParseLegTime(journey.ArrivalDateTime)
		if err != nil {
			return nil, fmt.Errorf("plan: journey results: %w", err)
		}
		legs := make([]Leg, 0, len(journey.Legs))
		for _, leg := range journey.Legs {
			parsed, err := parseLeg(leg)
			if err != nil {
				return nil, err
			}
			legs = append(legs, parsed)
		}
		var fare *int
		if journey.Fare != nil {
			cost := journey.Fare.TotalCost
			fare = &cost
		}
		options = append(options, Option{
			Depart: depart,
			Arrive: arrive,
			Legs:   legs,
			Fare:   fare,
		})
	}
	return options, nil
}

func parseLeg(leg legPayload) (Leg, error) {
	start, err := ref.ParseLegTime(leg.DepartureTime)
	if err != nil {
		return Leg{}, fmt.Errorf("plan: leg times: %w", err)
	}
	end, err := ref.ParseLegTime(leg.ArrivalTime)
	if err != nil {
		return Leg{}, fmt.Errorf("plan: leg times: %w", err)
	}
	scheduledStart := start
	if leg.ScheduledDepartureTime != "" {
		if parsed, err := ref.ParseLegTime(leg.ScheduledDepartureTime); err == nil {
			scheduledStart = parsed
		}
	}
	scheduledEnd := end
	if leg.ScheduledArrivalTime != "" {
		if parsed, err := ref.ParseLegTime(leg.ScheduledArrivalTime); err == nil {
			scheduledEnd = parsed
		}
	}
	mode := strings.ToLower(strings.TrimSpace(leg.Mode.ID))
	line, direction := "", ""
	if len(leg.RouteOptions) > 0 {
		line = strings.ToLower(strings.TrimSpace(leg.RouteOptions[0].LineIdentifier.ID))
		direction = leg.RouteOptions[0].Direction
	}
	stops := make([]string, 0, len(leg.Path.StopPoints)+2)
	seen := map[string]bool{}
	addStop := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		stops = append(stops, id)
	}
	// Platform-level ids travel only where no station id exists: bus
	// boarding stops have no station record, while rail platforms share
	// their station's record and only add noise to the joins.
	departure, arrival := leg.DeparturePoint, leg.ArrivalPoint
	if departure.NaptanID == "" {
		addStop(departure.IndividualStopID)
	} else {
		addStop(departure.NaptanID)
	}
	for _, stop := range leg.Path.StopPoints {
		addStop(stop.ID)
	}
	if arrival.NaptanID == "" {
		addStop(arrival.IndividualStopID)
	} else {
		addStop(arrival.NaptanID)
	}
	_, timetable := timetableModes[mode]
	return Leg{
		Mode:           mode,
		Line:           line,
		Direction:      direction,
		BoardingStop:   departure.CommonName,
		AlightingStop:  arrival.CommonName,
		From:           departure.NaptanID,
		To:             arrival.NaptanID,
		Stops:          stops,
		Start:          start,
		End:            end,
		ScheduledStart: scheduledStart,
		ScheduledEnd:   scheduledEnd,
		Timetable:      timetable,
		StatusUnknown:  timetable,
		Path:           leg.Path.LineString,
		DurationMin:    leg.Duration,
	}, nil
}
