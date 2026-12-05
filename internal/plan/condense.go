package plan

import (
	"fmt"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// Step-free values for a condensed option: a trip the planner routed for
// step-free access with no access issue is yes, any access issue makes it
// no, and anything else is unknown.
const (
	stepFreeYes     = "yes"
	stepFreeNo      = "no"
	stepFreeUnknown = "unknown"
)

// londonLayout is ISO 8601 with a numeric London offset: RFC 3339 would
// print the winter offset as Z.
const londonLayout = "2006-01-02T15:04:05-07:00"

// londonTime formats t as London time; a zero time is left out.
func londonTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(ref.London()).Format(londonLayout)
}

// CondensedIssue is one issue as the agent reads it. An answer carries
// each text once: the first issue with a text that repeats gets an ID,
// and later ones point at it with SameAs instead of copying the text.
type CondensedIssue struct {
	ID        int             `json:"id,omitzero"`
	SameAs    int             `json:"same_as,omitzero"`
	Severity  issues.Severity `json:"severity"`
	Kind      issues.Kind     `json:"kind"`
	Text      string          `json:"text,omitempty"`
	Line      string          `json:"line,omitempty"`
	Place     string          `json:"place,omitempty"`
	ValidFrom string          `json:"valid_from,omitempty"`
	ValidTo   string          `json:"valid_to,omitempty"`
}

// condenseIssue renames an issue's fields and puts its window in London
// time. The line is dropped here: a leg's issues share the leg's line.
func condenseIssue(issue issues.Issue) CondensedIssue {
	return CondensedIssue{
		Severity:  issue.Severity,
		Kind:      issue.Kind,
		Text:      issue.Text,
		Place:     issue.Place,
		ValidFrom: londonTime(issue.Validity.Start),
		ValidTo:   londonTime(issue.Validity.End),
	}
}

// CondensedLeg is one leg of a condensed option: how and where the
// traveller rides, when, and what is wrong on the way. Stop ids and
// directions stay in the route token unless the caller asked for detail.
type CondensedLeg struct {
	Mode   string           `json:"mode"`
	Line   string           `json:"line,omitempty"`
	From   string           `json:"from,omitempty"`
	To     string           `json:"to,omitempty"`
	Start  string           `json:"start"`
	End    string           `json:"end"`
	Issues []CondensedIssue `json:"issues,omitempty"`
	// TimetableOnly marks scheduled rather than live times, and
	// StatusUnknown a leg whose running status cannot be read: no issues
	// on it does not mean a good service.
	TimetableOnly bool `json:"timetable_only,omitzero"`
	StatusUnknown bool `json:"status_unknown,omitzero"`
	// The rest is filled for a detailed answer only.
	Direction   string   `json:"direction,omitempty"`
	FromID      string   `json:"from_id,omitempty"`
	ToID        string   `json:"to_id,omitempty"`
	Stops       []string `json:"stops,omitempty"`
	DurationMin int      `json:"duration_min,omitzero"`
	// stopArea is the boarding station id, for the boarding lookup.
	stopArea string
}

// CondensedOption is one route option cut to the fields the agent reads:
// identity, times, cost, shape and issues. Fare is null when the backend
// omitted it. Boarding is null unless step-free boarding detail is
// known. RouteToken is the signed check_route token for this option.
type CondensedOption struct {
	ID            string         `json:"id"`
	Summary       string         `json:"summary"`
	Depart        string         `json:"depart"`
	Arrive        string         `json:"arrive"`
	DurationMin   int            `json:"duration_min"`
	WalkingMin    int            `json:"walking_min"`
	Changes       int            `json:"changes"`
	Fare          *int           `json:"fare_pence"`
	Modes         []string       `json:"modes"`
	StepFree      string         `json:"step_free"`
	Labels        []string       `json:"labels,omitempty"`
	WorstSeverity string         `json:"worst_severity"`
	Legs          []CondensedLeg `json:"legs"`
	Boarding      *Boarding      `json:"boarding"`
	RouteToken    string         `json:"route_token,omitempty"`
}

// Boarding is the level-boarding car and door detail for a step-free
// trip, taken from the station data feed. Nil when step-free travel was
// not requested or the platform has no published detail.
type Boarding struct {
	Stop   string `json:"stop"`
	Line   string `json:"line"`
	Detail string `json:"detail"`
}

// CondenseOptions cuts enriched options to the agent-facing fields.
func CondenseOptions(options []Option) []CondensedOption {
	out := make([]CondensedOption, 0, len(options))
	for i, option := range options {
		out = append(out, condenseOption(i, option))
	}
	return out
}

// condenseOption cuts one option: identity, times, cost, shape and the
// issues on each leg.
func condenseOption(index int, option Option) CondensedOption {
	legs := make([]CondensedLeg, 0, len(option.Legs))
	var all []issues.Issue
	var modes []string
	seenModes := map[string]bool{}
	walking, transit := 0, 0
	for _, leg := range option.Legs {
		if leg.Mode == "walking" {
			walking += leg.DurationMin
		} else {
			transit++
		}
		if !seenModes[leg.Mode] {
			seenModes[leg.Mode] = true
			modes = append(modes, leg.Mode)
		}
		all = append(all, leg.Issues...)
		var found []CondensedIssue
		for _, issue := range leg.Issues {
			found = append(found, condenseIssue(issue))
		}
		legs = append(legs, CondensedLeg{
			Mode:          leg.Mode,
			Line:          leg.Line,
			From:          ShortStop(leg.BoardingStop),
			To:            ShortStop(leg.AlightingStop),
			Start:         londonTime(leg.Start),
			End:           londonTime(leg.End),
			Issues:        found,
			TimetableOnly: leg.Timetable,
			StatusUnknown: leg.StatusUnknown,
			stopArea:      leg.From,
		})
	}
	var fare *int
	if option.Fare != nil {
		cost := *option.Fare
		fare = &cost
	}
	duration := int(option.Arrive.Sub(option.Depart).Round(time.Minute).Minutes())
	if duration < 0 {
		duration = 0
	}
	worst := worstSeverity(all)
	if option.Blocked {
		worst = string(issues.SeverityBlocking)
	}
	return CondensedOption{
		ID:            optionID(index),
		Summary:       summarize(option, duration),
		Depart:        londonTime(option.Depart),
		Arrive:        londonTime(option.Arrive),
		DurationMin:   duration,
		WalkingMin:    walking,
		Changes:       max(transit-1, 0),
		Fare:          fare,
		Modes:         modes,
		StepFree:      stepFreeUnknown,
		WorstSeverity: worst,
		Legs:          legs,
	}
}

// detailLegs adds what the condensed form leaves out to each leg: the
// full stop names, ids, direction, stops and minutes. Options keep the
// planner's order, so indexes match.
func detailLegs(options []CondensedOption, planned []Option) {
	for i := range options {
		for k := range options[i].Legs {
			leg, full := &options[i].Legs[k], planned[i].Legs[k]
			leg.From, leg.To = full.BoardingStop, full.AlightingStop
			leg.Direction = full.Direction
			leg.FromID, leg.ToID = full.From, full.To
			leg.Stops = full.Stops
			leg.DurationMin = full.DurationMin
		}
	}
}

// ShortStop drops the suffix most station names share: the leg's mode
// already says what kind of station it is.
func ShortStop(name string) string {
	for _, suffix := range []string{" Underground Station", " Rail Station", " DLR Station"} {
		if short, ok := strings.CutSuffix(name, suffix); ok {
			return short
		}
	}
	return name
}

// dedupeIssueText keeps one copy of each issue text across the options.
func dedupeIssueText(options []CondensedOption) {
	first := map[string]*CondensedIssue{}
	ids := 0
	for i := range options {
		for _, leg := range options[i].Legs {
			for k := range leg.Issues {
				issue := &leg.Issues[k]
				if issue.Text == "" {
					continue
				}
				original, seen := first[issue.Text]
				if !seen {
					first[issue.Text] = issue
					continue
				}
				if original.ID == 0 {
					ids++
					original.ID = ids
				}
				*issue = CondensedIssue{SameAs: original.ID, Severity: issue.Severity, Kind: issue.Kind}
			}
		}
	}
}

// optionID names condensed options A, B, … past Z with AA, AB and so on.
func optionID(index int) string {
	name := ""
	for n := index; ; n = n/26 - 1 {
		name = string(rune('A'+n%26)) + name
		if n < 26 {
			break
		}
	}
	return name
}

// summarize joins one short bit per leg with the trip's times. Legs
// already carry boarding and alighting names, so the summary names only
// lines and street legs to stay inside the token budget.
func summarize(option Option, duration int) string {
	parts := make([]string, 0, len(option.Legs))
	for _, leg := range option.Legs {
		parts = append(parts, describeLeg(leg))
	}
	depart := option.Depart.In(ref.London()).Format("15:04")
	arrive := option.Arrive.In(ref.London()).Format("15:04")
	return fmt.Sprintf("%s: %s → %s, %d min", strings.Join(parts, ", "), depart, arrive, duration)
}

// describeLeg names one leg the way the summary reads it: rides by line,
// street legs by mode and minutes.
func describeLeg(leg Leg) string {
	if leg.Line != "" {
		if leg.Mode == "bus" {
			return "bus " + leg.Line
		}
		return titleLine(leg.Line) + " line"
	}
	if leg.Mode == "walking" {
		return fmt.Sprintf("walk %d min", leg.DurationMin)
	}
	return leg.Mode
}

// titleLine capitalises a line id word by word for the summary.
func titleLine(line string) string {
	words := strings.FieldsFunc(line, func(r rune) bool { return r == '-' || r == ' ' })
	for i, word := range words {
		words[i] = strings.ToUpper(word[:1]) + word[1:]
	}
	return strings.Join(words, " ")
}

// worstSeverity folds every leg issue to the worst of our scale, or
// "none" when the option carries no issues.
func worstSeverity(found []issues.Issue) string {
	worst := ""
	for _, issue := range found {
		if rankSeverity(string(issue.Severity)) < rankSeverity(worst) {
			worst = string(issue.Severity)
		}
	}
	if worst == "" {
		return "none"
	}
	return worst
}

// rankSeverity orders severities worst first; unknown and empty rank last.
func rankSeverity(severity string) int {
	switch issues.Severity(severity) {
	case issues.SeverityBlocking:
		return 0
	case issues.SeverityMajor:
		return 1
	case issues.SeverityMinor:
		return 2
	case issues.SeverityInfo:
		return 3
	default:
		return 4
	}
}
