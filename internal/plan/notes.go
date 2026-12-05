package plan

import (
	"fmt"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// silenceNotes explains closures the planner routed around without saying:
// planned works touching the trip's key stations on a line none of the
// options uses. One note per line, however many works it lists.
func silenceNotes(statuses []issues.LineStatus, options []Option, from, to string) []issues.Issue {
	if len(options) == 0 {
		return nil
	}
	start, end := options[0].Depart, options[0].Arrive
	used := map[string]bool{}
	keys := map[string]bool{from: true, to: true}
	for _, option := range options {
		if option.Depart.Before(start) {
			start = option.Depart
		}
		if option.Arrive.After(end) {
			end = option.Arrive
		}
		for _, leg := range option.Legs {
			used[strings.ToLower(leg.Line)] = true
			keys[leg.From] = true
			keys[leg.To] = true
		}
	}
	delete(keys, "")

	var notes []issues.Issue
	noted := map[string]bool{}
	for _, status := range statuses {
		if !strings.EqualFold(status.Category, "PlannedWork") {
			continue
		}
		if used[strings.ToLower(status.Line)] {
			continue
		}
		span, ok := overlappingSpan(status.Validity, start, end)
		if !ok {
			continue
		}
		place, ok := touchedStop(status.Stops, keys)
		if !ok {
			continue
		}
		if noted[status.Line] {
			continue
		}
		noted[status.Line] = true
		notes = append(notes, silentNote(status, place, span))
	}
	return notes
}

// overlappingSpan returns the first validity window covering the trip.
func overlappingSpan(validity []ref.Span, start, end time.Time) (ref.Span, bool) {
	for _, span := range validity {
		if span.Overlaps(start, end) {
			return span, true
		}
	}
	return ref.Span{}, false
}

// touchedStop returns the first affected stop that is a key station of the
// trip: the origin, the destination or an interchange.
func touchedStop(stops []string, keys map[string]bool) (string, bool) {
	for _, stop := range stops {
		if keys[stop] {
			return stop, true
		}
	}
	return "", false
}

func silentNote(status issues.LineStatus, place string, span ref.Span) issues.Issue {
	return issues.Issue{
		Severity: issues.SeverityInfo,
		Kind:     issues.KindPlannedWork,
		Text: fmt.Sprintf("Planned works affect the %s line on this trip; "+
			"none of the planned options uses it.", status.Line),
		Line:     status.Line,
		Place:    place,
		Validity: span,
	}
}
