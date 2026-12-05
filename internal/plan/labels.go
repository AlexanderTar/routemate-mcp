package plan

import (
	"slices"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// Confidence values for a condensed answer: live trips use live times,
// planned trips use timetables and published works, and trips past the
// works horizon use timetables only.
const (
	ConfidenceLive    = "live"
	ConfidencePlanned = "planned"
	ConfidenceBeyond  = "beyond_published_works"
)

// worksHorizon bounds the planned-works feed: works publish about 12
// weeks ahead, so later trips answer from timetables only.
const worksHorizon = 84 * 24 * time.Hour

// liveWindow bounds now-ish trips: legs starting within the next hour
// use live times and conditions.
const liveWindow = time.Hour

// CondensedResult is one condensed trip: the options plus the response
// envelope the tool passes through.
type CondensedResult struct {
	Options         []CondensedOption `json:"options"`
	Notes           []CondensedIssue  `json:"notes,omitempty"`
	RetrievedAt     string            `json:"retrieved_at"`
	ValidForMinutes int               `json:"valid_for_minutes"`
	Confidence      string            `json:"confidence"`
}

// CondenseResult cuts, marks, labels and boards one planned trip, mints a
// short route token for every option, and wraps it in the response
// envelope. Tokens mint for caller, so eviction past her cap drops her
// own ids, never another caller's.
func CondenseResult(result Result, prefs Preferences, stations *ref.StationData, now time.Time, store *TokenStore, caller string) (CondensedResult, error) {
	options := MarkStepFree(CondenseOptions(result.Options), prefs)
	// With a lift or station feed down, finding no access issue does not
	// make a trip step-free.
	if slices.Contains(result.Degraded, "lift") || slices.Contains(result.Degraded, "station_disruption") {
		for i := range options {
			if options[i].StepFree == stepFreeYes {
				options[i].StepFree = stepFreeUnknown
			}
		}
	}
	options = LabelOptions(options)
	options = AttachBoarding(options, stations, prefs)
	// Options keep the planner's order, so index i is the same trip.
	for i := range options {
		token := NewRouteToken(result.Applied.From, result.Applied.To, result.Options[i], now)
		options[i].RouteToken = store.MintFor(caller, token, now)
	}
	// A detailed answer repeats every issue in full; the default carries
	// each text once to stay inside the token budget.
	if result.Applied.Detail == DetailFull {
		detailLegs(options, result.Options)
	} else {
		dedupeIssueText(options)
	}
	var notes []CondensedIssue
	for _, note := range result.Notes {
		condensed := condenseIssue(note)
		condensed.Line = note.Line
		notes = append(notes, condensed)
	}
	confidence, valid := ConfidenceFor(requestedDepart(result, now), now)
	return CondensedResult{
		Options:         options,
		Notes:           notes,
		RetrievedAt:     londonTime(now),
		ValidForMinutes: valid,
		Confidence:      confidence,
	}, nil
}

// LabelOptions tags the cheapest, quickest and easiest option of each
// kind. Every option sharing a minimum carries the label.
func LabelOptions(options []CondensedOption) []CondensedOption {
	out := slices.Clone(options)
	if len(out) == 0 {
		return out
	}
	fastest, fewest, walking := out[0].DurationMin, out[0].Changes, out[0].WalkingMin
	for _, option := range out[1:] {
		fastest = min(fastest, option.DurationMin)
		fewest = min(fewest, option.Changes)
		walking = min(walking, option.WalkingMin)
	}
	cheapest := -1
	for _, option := range out {
		if option.Fare != nil && (cheapest < 0 || *option.Fare < cheapest) {
			cheapest = *option.Fare
		}
	}
	add := func(option *CondensedOption, label string) {
		if !slices.Contains(option.Labels, label) {
			option.Labels = append(option.Labels, label)
		}
	}
	for i := range out {
		option := &out[i]
		if option.DurationMin == fastest {
			add(option, "fastest")
		}
		if option.Changes == fewest {
			add(option, "fewest_changes")
		}
		if option.WalkingMin == walking {
			add(option, "least_walking")
		}
		if option.Fare != nil && *option.Fare == cheapest {
			add(option, "cheapest")
		}
		if option.StepFree == stepFreeYes {
			add(option, "step_free")
		}
	}
	return out
}

// accessKinds are the issue kinds that break step-free travel: a lift
// outage or a station closure on any leg of the option.
var accessKinds = map[issues.Kind]bool{
	issues.KindLiftOutage:     true,
	issues.KindStationClosure: true,
}

// MarkStepFree reports step-free access per option from the request and
// the joined issues: requested and clean is yes, any access issue is no,
// anything else is unknown.
func MarkStepFree(options []CondensedOption, prefs Preferences) []CondensedOption {
	out := slices.Clone(options)
	requested := requestsStepFree(prefs)
	for i := range out {
		option := &out[i]
		broken := false
		for _, leg := range option.Legs {
			for _, issue := range leg.Issues {
				if accessKinds[issue.Kind] {
					broken = true
					break
				}
			}
			if broken {
				break
			}
		}
		switch {
		case broken:
			option.StepFree = stepFreeNo
		case requested:
			option.StepFree = stepFreeYes
		default:
			option.StepFree = stepFreeUnknown
		}
	}
	return out
}

// requestsStepFree reports whether the caller asked for step-free travel.
func requestsStepFree(prefs Preferences) bool {
	for _, level := range prefs.Access {
		if level == "step_free_to_platform" || level == "step_free_to_train" {
			return true
		}
	}
	return false
}

// AttachBoarding adds level-boarding detail to each option's first
// vehicle leg when the caller asked for step-free travel and the station
// feed publishes a designated level-access point for that platform.
// Anything else leaves boarding null.
func AttachBoarding(options []CondensedOption, stations *ref.StationData, prefs Preferences) []CondensedOption {
	out := slices.Clone(options)
	if stations == nil || !requestsStepFree(prefs) {
		return out
	}
	for i := range out {
		option := &out[i]
		for _, leg := range option.Legs {
			if leg.Line == "" || leg.stopArea == "" {
				continue
			}
			if detail, ok := boardingDetail(stations, leg.stopArea, leg.Line); ok {
				option.Boarding = &Boarding{Stop: leg.stopArea, Line: leg.Line, Detail: detail}
				break
			}
		}
	}
	return out
}

// boardingDetail returns the published level-boarding detail for a stop
// area on a line: the first designated row carrying a location.
func boardingDetail(stations *ref.StationData, stopArea, line string) (string, bool) {
	for _, row := range stations.LevelAccess(stopArea, line) {
		if row.Designated && row.Location != "" {
			return row.Location, true
		}
	}
	return "", false
}

// requestedDepart recovers the trip time the caller asked for: the
// applied depart echo first, then the arrive echo, then the earliest
// planned departure, then now. Option times follow the request on real
// data, but the echo is what the caller meant.
func requestedDepart(result Result, now time.Time) time.Time {
	for _, echo := range []string{result.Applied.DepartAt, result.Applied.ArriveBy} {
		if echo == "" {
			continue
		}
		if at, err := time.Parse(time.RFC3339, echo); err == nil {
			return at
		}
	}
	depart := now
	for i, option := range result.Options {
		if i == 0 || option.Depart.Before(depart) {
			depart = option.Depart
		}
	}
	return depart
}

// ConfidenceFor reports which data a trip departing at depart uses, and
// how long the answer stays valid: live times within the hour, timetables
// with published works inside the horizon, timetables only past it.
func ConfidenceFor(depart, now time.Time) (string, int) {
	switch {
	case !depart.After(now.Add(liveWindow)):
		return ConfidenceLive, 2
	case !depart.After(now.Add(worksHorizon)):
		return ConfidencePlanned, 60
	default:
		return ConfidenceBeyond, 24 * 60
	}
}
