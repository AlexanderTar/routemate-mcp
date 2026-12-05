package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// StationDisruption is one station notice: the affected stop, its station,
// the backend type, text and window.
type StationDisruption struct {
	Atco        string
	StationAtco string
	Name        string
	Description string
	Type        string
	Validity    ref.Span
}

// FetchStationDisruptions returns the current station notices for the given
// station ids.
func FetchStationDisruptions(ctx context.Context, client *tfl.Client, ids []string) ([]StationDisruption, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	resp, err := client.Get(ctx, "/StopPoint/"+escapeIDs(ids)+"/Disruption")
	if err != nil {
		return nil, fmt.Errorf("issues: station disruptions: %w", err)
	}
	return parseStationDisruptions(resp.Body)
}

// stationPayload mirrors one backend station notice.
type stationPayload struct {
	AtcoCode        string `json:"atcoCode"`
	StationAtcoCode string `json:"stationAtcoCode"`
	CommonName      string `json:"commonName"`
	Description     string `json:"description"`
	Type            string `json:"type"`
	FromDate        string `json:"fromDate"`
	ToDate          string `json:"toDate"`
}

func parseStationDisruptions(body []byte) ([]StationDisruption, error) {
	var items []stationPayload
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("issues: station disruptions: %w", err)
	}
	var out []StationDisruption
	for _, item := range items {
		if item.AtcoCode == "" {
			continue
		}
		span, err := ref.ParseSpan(item.FromDate, item.ToDate)
		if err != nil {
			continue
		}
		out = append(out, StationDisruption{
			Atco:        item.AtcoCode,
			StationAtco: item.StationAtcoCode,
			Name:        item.CommonName,
			Description: item.Description,
			Type:        item.Type,
			Validity:    span,
		})
	}
	return out, nil
}

// stationSeverity maps the backend notice type onto our scale: closures
// block the trip, part closures are major, interchange messages minor, and
// plain information stays informational.
func StationSeverity(typ string) Severity {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "closure":
		return SeverityBlocking
	case "part closure":
		return SeverityMajor
	case "interchange message":
		return SeverityMinor
	default:
		return SeverityInfo
	}
}

// stopsTrainsCalling reports whether a pass-through station notice still
// affects a traveller who does not board, alight or change there: only
// closures that stop trains calling.
func stopsTrainsCalling(typ string) bool {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "closure", "part closure":
		return true
	default:
		return false
	}
}

// lineMentions lists how a line id is worded in station notices: the plain
// name plus the variants the backend uses ("Hammersmith & City" and
// "Hammersmith and City", "DLR" and "Docklands").
func lineMentions(line string) []string {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "hammersmith-city":
		return []string{"hammersmith & city", "hammersmith and city", "hammersmith-city"}
	case "waterloo-city":
		return []string{"waterloo & city", "waterloo and city", "waterloo-city"}
	case "dlr":
		return []string{"dlr", "docklands"}
	default:
		return []string{strings.ToLower(strings.TrimSpace(line))}
	}
}

// lineSubject reports whether the notice is about the line: the affected
// line heads the notice ("Piccadilly Line: No service ..."), while other
// lines may appear as alternatives ("Please use the Metropolitan line").
func lineSubject(description, line string) bool {
	lower := strings.ToLower(description)
	for _, mention := range lineMentions(line) {
		if mention == "" {
			continue
		}
		if strings.Contains(lower, mention+" line:") || strings.Contains(lower, mention+":") {
			return true
		}
	}
	return false
}

// namesAnotherLine reports whether the notice is about a line other than
// the leg's: pass-through part closures are line-specific, so a
// Metropolitan leg passing Rayners Lane is unaffected by the Piccadilly
// notice there. Notices about the leg's own line, or about no named line,
// still apply.
func namesAnotherLine(description, line string) bool {
	if lineSubject(description, line) {
		return false
	}
	for _, candidate := range RailLines {
		if strings.EqualFold(candidate, line) {
			continue
		}
		if lineSubject(description, candidate) {
			return true
		}
	}
	return false
}

// JoinStationIssues attaches station notices to the leg: boarding,
// alighting and interchange stations weigh fully, while stations only
// passed through raise only closures that stop trains calling. The notice
// must cover the time on the leg under the shared validity-window rule.
func JoinStationIssues(leg Leg, disruptions []StationDisruption, interchange []string) []Issue {
	key := map[string]bool{}
	if len(leg.Stops) > 0 {
		key[leg.Stops[0]] = true
		key[leg.Stops[len(leg.Stops)-1]] = true
	}
	for _, stop := range interchange {
		key[stop] = true
	}
	var out []Issue
	for _, disruption := range disruptions {
		station := ""
		if slices.Contains(leg.Stops, disruption.Atco) {
			station = disruption.Atco
		} else if disruption.StationAtco != "" && slices.Contains(leg.Stops, disruption.StationAtco) {
			station = disruption.StationAtco
		} else {
			continue
		}
		if !key[station] {
			if !stopsTrainsCalling(disruption.Type) {
				continue
			}
			// Pass-through part closures name their line: a notice for
			// another line's closure does not stop this leg's trains.
			if strings.EqualFold(strings.TrimSpace(disruption.Type), "part closure") &&
				namesAnotherLine(disruption.Description, leg.Line) {
				continue
			}
		}
		if !disruption.Validity.Overlaps(leg.Start, leg.End) {
			continue
		}
		out = append(out, Issue{
			Severity: StationSeverity(disruption.Type),
			Kind:     KindStationClosure,
			Text:     disruption.Description,
			Line:     leg.Line,
			Place:    disruption.Name,
			Validity: disruption.Validity,
		})
	}
	return out
}
