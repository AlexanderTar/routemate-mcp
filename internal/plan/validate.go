package plan

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// defaultMaxOptions caps the options when the caller leaves max_options
// unset, the documented default.
const defaultMaxOptions = 4

// maxEarlyArrival bounds how early an arrive-by-only answer may land: the
// probes show the planner answering an arrive-by with last trains the night
// before, or night buses hours before a daytime arrival on a day with no
// service, so anything earlier misses the window and comes back marked.
const maxEarlyArrival = 6 * time.Hour

// validateOptions enforces the option rules with the default balanced
// ranking: legs through closed sections mark their option blocked,
// options outside the requested window are dropped, and bus legs
// boarding at a skipped stop are marked major. Fitting options come back
// ordered by compound score with the fastest, fewest-changes and
// cheapest always surviving the cap; blocked options stay last. When
// nothing fits the window, the closest options come back marked outside
// it.
func validateOptions(options []Option, window ref.RequestWindow, maxOptions int) ([]Option, string) {
	return validateRanked(options, window, "balanced", maxOptions)
}

// validateRanked enforces the option rules and orders fitting options by
// the ranking for optimise: an explicit fastest, fewest_changes,
// least_walking or cheapest sorts by that criterion first with the
// compound score as the tiebreak; balanced sorts by score. Closeness to
// the requested time breaks remaining ties. Blocked options stay last.
// When nothing fits, the closest come back marked outside it, as today.
func validateRanked(options []Option, window ref.RequestWindow, optimise string, maxOptions int) ([]Option, string) {
	if maxOptions <= 0 {
		maxOptions = defaultMaxOptions
	}
	for i := range options {
		markBlocked(&options[i])
		markSkippedStops(&options[i])
	}
	kept := make([]Option, 0, len(options))
	for _, option := range options {
		if fitsWindow(option, window) {
			kept = append(kept, option)
		}
	}
	if len(kept) > 0 {
		var usable, blocked []Option
		for _, option := range kept {
			if option.Blocked {
				blocked = append(blocked, option)
			} else {
				usable = append(usable, option)
			}
		}
		sortRanked(usable, window, optimise)
		sortRanked(blocked, window, optimise)
		capped := capRanked(usable, maxOptions)
		if len(capped) < maxOptions {
			rest := min(maxOptions-len(capped), len(blocked))
			capped = append(capped, blocked[:rest]...)
		}
		// The bests exceed the cap: capped already holds them all.
		return capped, ""
	}
	if len(options) == 0 {
		return nil, ""
	}
	closest := slices.Clone(options)
	sortClosest(closest, window)
	closest = capOptions(closest, maxOptions)
	for i := range closest {
		closest[i].OutsideWindow = true
	}
	return closest, fmt.Sprintf("No option fits the requested window; showing the %d closest outside it.", len(closest))
}

// blocksTravel reports whether one issue stops a leg being travelled as
// planned: a blocking issue on any leg, or planned works at major
// severity on a leg that is not the replacement bus running around the
// closure. The planner's validation and check_route both use it.
func blocksTravel(mode string, issue issues.Issue) bool {
	return BlocksTravel(mode, issue.Kind, issue.Severity)
}

// BlocksTravel reports whether an issue of the given kind and severity
// stops a leg of the given mode being travelled as planned. It is the
// exported form of blocksTravel for condensed answers, which no longer
// carry the full issue.
func BlocksTravel(mode string, kind issues.Kind, severity issues.Severity) bool {
	if severity == issues.SeverityBlocking {
		return true
	}
	return kind == issues.KindPlannedWork && severity == issues.SeverityMajor &&
		mode != "replacement-bus"
}

// markBlocked flags options no traveller can take as planned: a leg with a
// blocking issue, or a rail leg the works feed closes (a planned closure
// reaches blocking on its own; a part closure arrives as major).
// Replacement-bus legs are the workaround for the closure, not travel
// through it, so their planned-work issues never block.
func markBlocked(option *Option) {
	for _, leg := range option.Legs {
		for _, issue := range leg.Issues {
			if blocksTravel(leg.Mode, issue) {
				option.Blocked = true
				return
			}
		}
	}
}

// markSkippedStops lifts a bus diversion to major when the leg boards or
// alights at a stop its own diversion lists as not served, and the
// diversion runs while the traveller is on the leg. A diversion outside
// its window drops to minor. The issue keeps its text and window; only
// the severity and the place change.
func markSkippedStops(option *Option) {
	for i := range option.Legs {
		leg := &option.Legs[i]
		if leg.Mode != "bus" {
			continue
		}
		for j := range leg.Issues {
			issue := &leg.Issues[j]
			if issue.Kind != issues.KindBusDiversion {
				continue
			}
			if !coversLeg(issue.Validity, leg.Start, leg.End) {
				if issue.Severity == issues.SeverityMajor {
					issue.Severity = issues.SeverityMinor
				}
				continue
			}
			skipped := ""
			switch {
			case diversionSkipsStop(issue.Text, leg.BoardingStop):
				skipped = leg.BoardingStop
			case diversionSkipsStop(issue.Text, leg.AlightingStop):
				skipped = leg.AlightingStop
			default:
				continue
			}
			if lessSevere(issue.Severity, issues.SeverityMajor) {
				issue.Severity = issues.SeverityMajor
				issue.Place = skipped
			}
		}
	}
}

// coversLeg reports whether a diversion window covers the time on the leg.
// Diversions without a window apply, the way the join treats entries with
// no validity periods.
func coversLeg(window ref.Span, start, end time.Time) bool {
	return window == ref.Span{} || window.Overlaps(start, end)
}

// diversionSkipsStop reports whether the diversion text lists the stop
// after a not-served marker.
func diversionSkipsStop(text, stop string) bool {
	if stop == "" {
		return false
	}
	lower := strings.ToLower(text)
	marker := strings.Index(lower, "not serv")
	if marker < 0 {
		return false
	}
	return strings.Contains(lower[marker:], strings.ToLower(stop))
}

// severityRank orders severities worst first.
func severityRank(severity issues.Severity) int {
	switch severity {
	case issues.SeverityBlocking:
		return 0
	case issues.SeverityMajor:
		return 1
	case issues.SeverityMinor:
		return 2
	default:
		return 3
	}
}

func lessSevere(a, b issues.Severity) bool {
	return severityRank(a) > severityRank(b)
}

// fitsWindow keeps options inside the requested window: arrivals at or
// before the arrive-by time, and, when both bounds are set, departures at
// or after the depart-at time. With only an arrive-by bound, arrivals more
// than maxEarlyArrival early miss the window too: nothing runs closer, so
// they come back marked instead of looking like fitting answers.
func fitsWindow(option Option, window ref.RequestWindow) bool {
	if window.HasArrive && option.Arrive.After(window.Arrive) {
		return false
	}
	if window.HasDepart && window.HasArrive && option.Depart.Before(window.Depart) {
		return false
	}
	if window.HasArrive && !window.HasDepart && window.Arrive.Sub(option.Arrive) > maxEarlyArrival {
		return false
	}
	return true
}

// sortClosest orders options by distance to the window: arrival distance
// when arriving by a time, departure distance otherwise.
func sortClosest(options []Option, window ref.RequestWindow) {
	distance := func(option Option) time.Duration {
		if window.HasArrive {
			return absDuration(option.Arrive.Sub(window.Arrive))
		}
		return absDuration(option.Depart.Sub(window.Depart))
	}
	slices.SortStableFunc(options, func(a, b Option) int {
		return cmp.Compare(distance(a), distance(b))
	})
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func capOptions(options []Option, maxOptions int) []Option {
	usableFirst := slices.Clone(options)
	slices.SortStableFunc(usableFirst, func(a, b Option) int {
		switch {
		case a.Blocked == b.Blocked:
			return 0
		case a.Blocked:
			return 1
		default:
			return -1
		}
	})
	if len(usableFirst) > maxOptions {
		return usableFirst[:maxOptions]
	}
	return usableFirst
}
