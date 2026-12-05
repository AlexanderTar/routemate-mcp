package issues

import (
	"slices"
	"strings"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// MapSeverity maps the backend's unordered numbers onto our scale. Unknown
// numbers stay informational: the text is always kept, so nothing is lost.
func MapSeverity(sev int) Severity {
	switch sev {
	case 1, 2, 4, 16, 20:
		return SeverityBlocking
	case 0, 3, 5, 6, 8, 11, 15:
		return SeverityMajor
	case 7, 9, 12, 14, 17:
		return SeverityMinor
	default:
		return SeverityInfo
	}
}

// JoinLeg attaches the statuses affecting the leg: same line, matching
// direction, overlapping stops, and a validity window covering the time
// the traveller is on the leg. Statuses with no sections apply line-wide;
// healthy entries (severity 10) never produce issues.
func JoinLeg(leg Leg, statuses []LineStatus) []Issue {
	var out []Issue
	for _, status := range statuses {
		if status.Severity == 10 {
			continue
		}
		if !strings.EqualFold(status.Line, leg.Line) {
			continue
		}
		if !matchSection(leg, status) {
			continue
		}
		span, ok := matchWindow(leg, status)
		if !ok {
			continue
		}
		kind := KindLineStatus
		if strings.EqualFold(status.Category, "PlannedWork") {
			kind = KindPlannedWork
		}
		out = append(out, Issue{
			Severity: MapSeverity(status.Severity),
			Kind:     kind,
			Text:     status.Reason,
			Line:     status.Line,
			Place:    sectionPlace(status),
			Validity: span,
		})
	}
	return out
}

// matchSection reports whether the affected sections touch the leg: the
// direction must match on the same route that shares a stop. The planner
// capitalises directions while the backend lower-cases them, so the
// comparison is case-insensitive. With neither routes nor stops listed the
// issue is line-wide and matches.
func matchSection(leg Leg, status LineStatus) bool {
	if len(status.Routes) == 0 && len(status.Stops) == 0 {
		return true
	}
	directionOK := len(status.Routes) == 0 || slices.ContainsFunc(status.Routes, func(route AffectedRoute) bool {
		return strings.EqualFold(route.Direction, leg.Direction)
	})
	if !directionOK {
		return false
	}
	if slices.ContainsFunc(status.Stops, func(stop string) bool {
		return slices.Contains(leg.Stops, stop)
	}) {
		return true
	}
	return slices.ContainsFunc(status.Routes, func(route AffectedRoute) bool {
		if !strings.EqualFold(route.Direction, leg.Direction) {
			return false
		}
		return slices.ContainsFunc(route.StopIDs, func(stop string) bool {
			return slices.Contains(leg.Stops, stop)
		})
	})
}

// sectionPlace names where the issue bites: the end stops of the first
// listed affected section, or the first affected stop, or empty for a
// line-wide issue.
func sectionPlace(status LineStatus) string {
	for _, route := range status.Routes {
		if len(route.StopIDs) == 1 {
			return route.StopIDs[0]
		}
		if len(route.StopIDs) > 1 {
			return route.StopIDs[0] + "-" + route.StopIDs[len(route.StopIDs)-1]
		}
	}
	if len(status.Stops) > 0 {
		return status.Stops[0]
	}
	return ""
}

// matchWindow applies the shared validity-window rule: an issue applies
// when its window covers any of the time on the leg. Entries with no
// validity periods apply, since only healthy entries lack them.
func matchWindow(leg Leg, status LineStatus) (span ref.Span, ok bool) {
	if len(status.Validity) == 0 {
		return ref.Span{}, true
	}
	for _, candidate := range status.Validity {
		if candidate.Overlaps(leg.Start, leg.End) {
			return candidate, true
		}
	}
	return ref.Span{}, false
}
