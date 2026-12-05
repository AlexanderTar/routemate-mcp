package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/plan"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// maxOptions bounds one answer. A concise one over answerBytes (about
// 2,000 tokens at four bytes each) drops options from the end, but keeps
// minOptions to compare; past that it cuts long issue texts, and past one
// option it drops notes and the least severe issues, never a closure that
// blocks travel. Detailed answers are never cut.
const (
	maxOptions  = 6
	minOptions  = 3
	answerBytes = 8000
)

// The detail values plan_journey accepts.
var details = map[string]string{"": plan.DetailSummary, "concise": plan.DetailSummary, "detailed": plan.DetailFull}

// textLimits are the lengths, in characters, issue texts are cut to in turn
// while a concise answer is still too long.
var textLimits = []int{240, 120}

// recheckHint rides on answers that are not live.
const recheckHint = "These times come from timetables and published works. Call check_route with the chosen option's route_token shortly before leaving."

type planInput struct {
	From        string            `json:"from" jsonschema:"station or stop id or name, UK postcode, street address or lat,lon (preferred when known)"`
	To          string            `json:"to" jsonschema:"as from; for a calendar event, the venue"`
	Via         string            `json:"via,omitempty" jsonschema:"optional place to pass through, as from"`
	DepartAt    string            `json:"depart_at,omitempty" jsonschema:"ISO 8601, London time without an offset; default now"`
	ArriveBy    string            `json:"arrive_by,omitempty" jsonschema:"ISO 8601; with depart_at too, both bound the trip"`
	Preferences *preferencesInput `json:"preferences,omitempty" jsonschema:"the traveller's preferences; nothing is remembered between calls"`
	MaxOptions  int               `json:"max_options,omitzero" jsonschema:"options to return, 1 to 6 (default 4); the fastest, fewest-changes and cheapest bests can exceed it"`
	Detail      string            `json:"detail,omitempty" jsonschema:"leave unset (concise) unless the user asks for every stop; detailed is much longer"`
}

type preferencesInput struct {
	ModesOnly     []string `json:"modes_only,omitempty" jsonschema:"use only these modes, e.g. tube, bus, dlr, elizabeth-line, overground, national-rail, walking"`
	ModesAvoid    []string `json:"modes_avoid,omitempty" jsonschema:"avoid these modes; a line name is not a mode, so compare the options instead"`
	Accessibility []string `json:"accessibility,omitempty" jsonschema:"none, step_free_to_platform, step_free_to_train, no_stairs, no_escalators, no_lifts"`
	Optimise      string   `json:"optimise,omitempty" jsonschema:"fastest, fewest_changes, least_walking, cheapest or balanced (default)"`
	MaxWalking    int      `json:"max_walking_minutes,omitzero"`
	WalkingSpeed  string   `json:"walking_speed,omitempty" jsonschema:"slow, average or fast"`
	Cycle         string   `json:"cycle,omitempty" jsonschema:"none, own_bike or cycle_hire"`
}

// assumedPlace reports what one input resolved to, so a wrong match shows.
type assumedPlace struct {
	Role    string  `json:"role" jsonschema:"from, to or via"`
	ID      string  `json:"id,omitempty"`
	Name    string  `json:"name"`
	Area    string  `json:"area,omitempty"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	Assumed bool    `json:"assumed,omitzero" jsonschema:"true when the server chose between candidates"`
	Note    string  `json:"note,omitempty"`
}

// applied echoes the time and preferences the plan used.
type applied struct {
	DepartAt      string   `json:"depart_at,omitempty"`
	ArriveBy      string   `json:"arrive_by,omitempty"`
	Modes         []string `json:"modes_only,omitempty"`
	ModesAvoid    []string `json:"modes_avoid,omitempty"`
	Accessibility []string `json:"accessibility,omitempty"`
	Optimise      string   `json:"optimise,omitempty"`
	MaxWalking    int      `json:"max_walking_minutes,omitzero"`
	WalkingSpeed  string   `json:"walking_speed,omitempty"`
	Cycle         string   `json:"cycle"`
	MaxOptions    int      `json:"max_options"`
	Detail        string   `json:"detail"`
}

type planOutput struct {
	Attribution string `json:"attribution"`
	plan.CondensedResult
	AssumedPlaces    []assumedPlace `json:"assumed_places"`
	Applied          applied        `json:"applied"`
	Notice           string         `json:"notice,omitempty"`
	UnavailableFeeds []string       `json:"unavailable_feeds,omitempty" jsonschema:"feeds that could not be read: missing issues from them does not mean there are none"`
	Hint             string         `json:"hint,omitempty"`
}

func (t *tools) planJourney(ctx context.Context, _ *mcp.CallToolRequest, in planInput) (*mcp.CallToolResult, planOutput, error) {
	var none planOutput
	detail, ok := details[in.Detail]
	if !ok {
		return nil, none, fmt.Errorf("unknown detail %q: use concise or detailed", in.Detail)
	}
	if in.MaxOptions < 0 || in.MaxOptions > maxOptions {
		return nil, none, fmt.Errorf("max_options %d is out of range: give 1 to %d", in.MaxOptions, maxOptions)
	}
	prefs := preferences(in.Preferences)
	times := plan.Times{DepartAt: in.DepartAt, ArriveBy: in.ArriveBy}
	now := t.cfg.Now()
	// Check the times and preferences before spending any lookups.
	if _, err := plan.BuildQuery(in.From, in.To, prefs, times, plan.CallOptions{MaxOptions: in.MaxOptions, Detail: detail}, now); err != nil {
		return nil, none, err
	}

	roles, inputs := []string{"from", "to"}, []string{in.From, in.To}
	if in.Via != "" {
		roles, inputs = append(roles, "via"), append(inputs, in.Via)
	}
	// Every backend answer behind the result is noted under reading, so the
	// answer is dated by its oldest live data and not called live when any
	// of it was served stale after a backend failure. Reference answers
	// never move the date.
	reading, used := tfl.WithLiveFreshness(ctx)
	// The places do not depend on each other, so they are looked up together.
	var wg sync.WaitGroup
	found := make([]ref.Resolution, len(inputs))
	failures := make([]error, len(inputs))
	resolver := ref.NewResolver(t.cfg.Client)
	for i, input := range inputs {
		wg.Go(func() { found[i], failures[i] = resolver.Resolve(reading, input) })
	}
	wg.Wait()
	var places []assumedPlace
	params := map[string]string{}
	for i, role := range roles {
		if failures[i] != nil {
			return nil, none, fmt.Errorf("%s: %w", role, failures[i])
		}
		place := found[i].Place
		params[role] = journeyParam(place)
		places = append(places, assumedPlace{
			Role: role, ID: place.ID, Name: place.Name, Area: place.Borough,
			Lat: place.Lat, Lon: place.Lon, Assumed: found[i].Assumed, Note: found[i].Note,
		})
	}

	planner := plan.NewPlanner(t.cfg.Client)
	planner.Now = t.cfg.Now
	stations, stationsErr := t.stations.Load(reading)
	planner.Stations = stations
	result, err := planner.Plan(reading, params["from"], params["to"], prefs, times,
		plan.CallOptions{Via: params["via"], MaxOptions: in.MaxOptions, Detail: detail})
	if err != nil {
		// The backend's own error names the request, which holds the
		// places, so it is not passed on.
		return nil, none, errors.New("no journey could be read: check from and to (lat,lon is most reliable), try another time or fewer restrictions, or retry in a minute")
	}
	if stationsErr != nil {
		// Without station data lift faults match no station.
		result.Degraded = append(result.Degraded, "lift", "station_data")
		slices.Sort(result.Degraded)
		result.Degraded = slices.Compact(result.Degraded)
	}
	asked := len(result.Options)
	textsCut := false
	for {
		condensed, err := plan.CondenseResult(result, prefs, stations, now, t.tokens, tfl.CallerFrom(ctx))
		if err != nil {
			return nil, none, err
		}
		out := planOutput{
			CondensedResult:  condensed,
			AssumedPlaces:    places,
			Applied:          echo(result.Applied, in.Detail),
			Notice:           result.Notice,
			UnavailableFeeds: result.Degraded,
		}
		dated := t.envelopeFor(used, condensed.Confidence, condensed.ValidForMinutes, usesNationalRail(condensed.Options))
		out.Attribution, out.RetrievedAt, out.ValidForMinutes, out.Confidence =
			dated.Attribution, dated.RetrievedAt, dated.ValidForMinutes, dated.Confidence
		if out.Confidence != plan.ConfidenceLive {
			out.Hint = recheckHint
		}
		shown := len(result.Options)
		switch {
		case shown == 0:
			out.Notice = strings.TrimSpace(out.Notice + " No route found: try another time, fewer restrictions or lat,lon places.")
		case shown < asked:
			out.Notice = strings.TrimSpace(fmt.Sprintf("%s Showing %d of %d options to keep the answer short; ask with detail=detailed to see them all.", out.Notice, shown, asked))
		}
		if detail == plan.DetailFull {
			return nil, out, nil
		}
		fits, err := fitsAnswer(out)
		if err != nil {
			return nil, none, err
		}
		if fits {
			return nil, out, nil
		}
		if shown > minOptions {
			// Options come in the planner's order, blocked ones last. Labels
			// and repeated issue texts are worked out again for what is left.
			result.Options = result.Options[:shown-1]
			continue
		}
		if !textsCut {
			textsCut = true
			if err := shortenToFit(&out); err != nil {
				return nil, none, err
			}
			if fits, err := fitsAnswer(out); err != nil {
				return nil, none, err
			} else if fits {
				return nil, out, nil
			}
		}
		if shown > 1 {
			result.Options = result.Options[:shown-1]
			continue
		}
		enforceLastMile(&out)
		return nil, out, nil
	}
}

// fitsAnswer measures out as the MCP SDK encodes it, with encoding/json.
func fitsAnswer(out planOutput) (bool, error) {
	encoded, err := json.Marshal(out)
	return len(encoded) <= answerBytes, err
}

// shortenToFit cuts issue texts, never an issue, until out fits or the
// shortest limit is reached.
func shortenToFit(out *planOutput) error {
	notice := out.Notice
	for _, limit := range textLimits {
		if cutIssueTexts(out, limit) {
			out.Notice = strings.TrimSpace(notice + " Long issue texts are shortened; ask with detail=detailed to read them in full.")
		}
		if fits, err := fitsAnswer(*out); fits || err != nil {
			return err
		}
	}
	return nil
}

// enforceLastMile shrinks a single-option answer until it fits: notes go
// first, then issue texts are cut shorter, then the least severe issues
// that do not block travel are dropped. Issues that block travel are never
// dropped, and neither are bus diversions lifted to major because the
// boarding or alighting stop is not served: dropping them would hide
// exactly the diversion that stops this leg. A closure that does not fit
// is still reported, and in that residual case the answer may stay over
// budget.
func enforceLastMile(out *planOutput) {
	if len(out.Notes) > 0 {
		out.Notes = nil
		out.Notice = strings.TrimSpace(out.Notice + " Some notes are left out to keep the answer short.")
	}
	for _, limit := range []int{240, 120, 60, 30} {
		if cutIssueTexts(out, limit) && !strings.Contains(out.Notice, "shortened") {
			out.Notice = strings.TrimSpace(out.Notice + " Long issue texts are shortened; ask with detail=detailed to read them in full.")
		}
		if fits, _ := fitsAnswer(*out); fits {
			return
		}
	}
	for _, drop := range []issues.Severity{issues.SeverityInfo, issues.SeverityMinor, issues.SeverityMajor} {
		dropped := false
		for i := range out.Options {
			for j := range out.Options[i].Legs {
				leg := &out.Options[i].Legs[j]
				mode := leg.Mode
				leg.Issues = slices.DeleteFunc(leg.Issues, func(issue plan.CondensedIssue) bool {
					if issue.Severity != drop {
						return false
					}
					if lastMileKeeps(mode, issue) {
						return false
					}
					dropped = true
					return true
				})
			}
		}
		if dropped && !strings.Contains(out.Notice, "left out") {
			out.Notice = strings.TrimSpace(out.Notice + " Some issues are left out to keep the answer short; ask with detail=detailed to see them.")
		}
		if fits, _ := fitsAnswer(*out); fits {
			return
		}
	}
}

// lastMileKeeps reports whether an issue survives the last mile of budget
// enforcement: issues that block travel, and bus diversions lifted to
// major because a skipped stop is the boarding or alighting stop.
func lastMileKeeps(mode string, issue plan.CondensedIssue) bool {
	if plan.BlocksTravel(mode, issue.Kind, issue.Severity) {
		return true
	}
	return issue.Kind == issues.KindBusDiversion && issue.Severity == issues.SeverityMajor
}

// cutIssueTexts shortens every issue text in out over limit characters,
// and reports whether any was.
func cutIssueTexts(out *planOutput, limit int) bool {
	cut := false
	for _, option := range out.Options {
		for _, leg := range option.Legs {
			cut = cutTexts(leg.Issues, limit) || cut
		}
	}
	return cutTexts(out.Notes, limit) || cut
}

// cutTexts shortens each issue text over limit characters, and reports
// whether any was.
func cutTexts(found []plan.CondensedIssue, limit int) bool {
	cut := false
	for i := range found {
		if text := []rune(found[i].Text); len(text) > limit {
			found[i].Text = strings.TrimSpace(string(text[:limit])) + "…"
			cut = true
		}
	}
	return cut
}

// journeyParam is how the journey planner takes a resolved place: its id,
// except that it reads a station hub id as a street name and needs the
// station's numeric code instead; failing both, its coordinates.
func journeyParam(p ref.Place) string {
	hub := strings.HasPrefix(strings.ToUpper(p.ID), "HUB")
	switch {
	case hub && p.ICS != "":
		return p.ICS
	case !hub && p.ID != "":
		return p.ID
	default:
		return fmt.Sprintf("%.6f,%.6f", p.Lat, p.Lon)
	}
}

func preferences(in *preferencesInput) plan.Preferences {
	if in == nil {
		return plan.Preferences{}
	}
	return plan.Preferences{
		ModesOnly:  in.ModesOnly,
		ModesAvoid: in.ModesAvoid,
		Access:     in.Accessibility,
		Optimise:   in.Optimise,
		MaxWalking: in.MaxWalking,
		WalkSpeed:  in.WalkingSpeed,
		Cycle:      in.Cycle,
	}
}

func echo(a plan.Applied, detail string) applied {
	out := applied{
		DepartAt: a.DepartAt, ArriveBy: a.ArriveBy,
		ModesAvoid: a.ModesAvoid, Accessibility: a.Access, Optimise: a.Optimise,
		MaxWalking: a.MaxWalking, WalkingSpeed: a.WalkSpeed, Cycle: a.Cycle,
		MaxOptions: a.MaxOptions, Detail: cmp.Or(detail, "concise"),
	}
	// With modes to avoid, Applied.Modes is the long list of the rest.
	if len(a.ModesAvoid) == 0 {
		out.Modes = a.Modes
	}
	return out
}

// usesNationalRail reports whether any option rides National Rail.
func usesNationalRail(options []plan.CondensedOption) bool {
	return slices.ContainsFunc(options, func(option plan.CondensedOption) bool {
		return slices.Contains(option.Modes, "national-rail")
	})
}
