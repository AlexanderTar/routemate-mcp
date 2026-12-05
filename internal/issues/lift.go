package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// LiftOutage is one lift fault: the backend station id (a NaPTAN or a hub
// id), the disrupted lift ids (v2), the ICS code and area codes (v1), the
// station name (v1), and the message.
type LiftOutage struct {
	Station   string
	LiftIDs   []string
	ICS       string
	StartArea string
	EndArea   string
	Name      string
	Message   string
}

// FetchLiftOutages returns the current lift faults with their station ids.
func FetchLiftOutages(ctx context.Context, client *tfl.Client) ([]LiftOutage, error) {
	resp, err := client.Get(ctx, "/Disruptions/Lifts/v2/")
	if err != nil {
		return nil, fmt.Errorf("issues: lift outages: %w", err)
	}
	return parseLiftOutages(resp.Body)
}

// liftV2Payload mirrors one backend v2 lift fault.
type liftV2Payload struct {
	StationID string   `json:"stationUniqueId"`
	LiftIDs   []string `json:"disruptedLiftUniqueIds"`
	Message   string   `json:"message"`
}

func parseLiftOutages(body []byte) ([]LiftOutage, error) {
	var items []liftV2Payload
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("issues: lift outages: %w", err)
	}
	var out []LiftOutage
	for _, item := range items {
		if item.StationID == "" {
			continue
		}
		out = append(out, LiftOutage{
			Station: item.StationID,
			LiftIDs: item.LiftIDs,
			Message: item.Message,
		})
	}
	return out, nil
}

// FetchLiftAreaOutages returns the lift faults with their ICS codes and
// area codes, which name the affected lines.
func FetchLiftAreaOutages(ctx context.Context, client *tfl.Client) ([]LiftOutage, error) {
	resp, err := client.Get(ctx, "/Disruptions/Lifts/")
	if err != nil {
		return nil, fmt.Errorf("issues: lift areas: %w", err)
	}
	return parseLiftAreaOutages(resp.Body)
}

// liftV1Payload mirrors one backend v1 lift fault.
type liftV1Payload struct {
	ICS       string `json:"icsCode"`
	Naptan    string `json:"naptanCode"`
	Name      string `json:"stopPointName"`
	StartArea string `json:"outageStartArea"`
	EndArea   string `json:"outageEndArea"`
	Message   string `json:"message"`
}

func parseLiftAreaOutages(body []byte) ([]LiftOutage, error) {
	var items []liftV1Payload
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("issues: lift areas: %w", err)
	}
	var out []LiftOutage
	for _, item := range items {
		if item.Naptan == "" {
			continue
		}
		out = append(out, LiftOutage{
			Station:   item.Naptan,
			ICS:       item.ICS,
			StartArea: item.StartArea,
			EndArea:   item.EndArea,
			Name:      item.Name,
			Message:   item.Message,
		})
	}
	return out, nil
}

// liftAreas returns the area codes available for narrowing the outage to a
// line: the v1 areas directly, or the station-data lift areas for the
// disrupted v2 lift ids.
func (o LiftOutage) liftAreas(data *ref.StationData) []string {
	if o.StartArea != "" || o.EndArea != "" {
		return []string{o.StartArea, o.EndArea}
	}
	if data == nil || len(o.LiftIDs) == 0 {
		return nil
	}
	var areas []string
	for _, lift := range data.Lifts(data.Hub(o.Station)) {
		if slices.Contains(o.LiftIDs, lift.ID) {
			areas = append(areas, lift.Areas...)
		}
	}
	return areas
}

// liftFault is one deduplicated outage: the v2 fault folded together with
// the v1 area rows sharing its hub and message. The v1 rows supply the ICS
// and area codes (and the station name) the v2 record lacks.
type liftFault struct {
	hub     string
	message string
	name    string
	parts   []LiftOutage
}

// faultAreas unions every part's area codes for line narrowing.
func (f liftFault) faultAreas(data *ref.StationData) []string {
	var out []string
	for _, part := range f.parts {
		out = append(out, part.liftAreas(data)...)
	}
	return out
}

// mergeLiftFaults folds v1 area rows into their v2 fault: rows sharing a
// hub and message describe one outage, so the leg gets one issue.
func mergeLiftFaults(outages []LiftOutage, hubOf func(string) string) []liftFault {
	var faults []liftFault
	index := map[string]int{}
	for _, outage := range outages {
		hub := hubOf(outage.Station)
		key := hub + "\x00" + outage.Message
		at, ok := index[key]
		if !ok {
			at = len(faults)
			index[key] = at
			faults = append(faults, liftFault{hub: hub, message: outage.Message})
		}
		if faults[at].name == "" {
			faults[at].name = outage.Name
		}
		faults[at].parts = append(faults[at].parts, outage)
	}
	return faults
}

// JoinLiftIssues attaches lift faults to the leg: the fault's station must
// share a hub with a boarding, alighting or interchange stop on the leg,
// narrowed to the leg's line so a lift fault on one line does not flag
// another line's leg at the same station. Lifts carry no dates, so every
// trip is flagged; trips after the as-of date say so in the text.
func JoinLiftIssues(leg Leg, outages []LiftOutage, data *ref.StationData, asOf time.Time, interchange []string) []Issue {
	hubOf := func(station string) string {
		if data != nil {
			return data.Hub(station)
		}
		return station
	}
	key := map[string]bool{}
	if len(leg.Stops) > 0 {
		key[leg.Stops[0]] = true
		key[leg.Stops[len(leg.Stops)-1]] = true
	}
	for _, stop := range interchange {
		key[stop] = true
	}
	legHubs := map[string]bool{}
	for stop := range key {
		legHubs[hubOf(stop)] = true
	}
	loc := ref.London()
	asDay := asOf.In(loc).Format("2006-01-02")
	var out []Issue
	for _, fault := range mergeLiftFaults(outages, hubOf) {
		if !legHubs[fault.hub] {
			continue
		}
		if !faultNamesLine(fault, data, leg.Line) {
			continue
		}
		text := fault.message
		if leg.Start.In(loc).Format("2006-01-02") > asDay {
			text += " Out of service as of " + asDay + "."
		}
		place := fault.hub
		if fault.name != "" {
			place = fault.name
		}
		out = append(out, Issue{
			Severity: SeverityMajor,
			Kind:     KindLiftOutage,
			Text:     strings.TrimSpace(text),
			Line:     leg.Line,
			Place:    place,
			Validity: ref.Span{},
		})
	}
	return out
}

// faultNamesLine reports whether the deduplicated fault's area codes name
// the leg's line. A fault whose areas name no line at all cannot be
// narrowed and matches any line at the station; one naming another line
// does not match.
func faultNamesLine(fault liftFault, data *ref.StationData, line string) bool {
	probe := ref.Lift{Areas: fault.faultAreas(data)}
	if len(probe.Areas) == 0 {
		return true
	}
	if ref.LiftServesLine(probe, line) {
		return true
	}
	for _, candidate := range RailLines {
		if ref.LiftServesLine(probe, candidate) {
			return false
		}
	}
	return true
}
