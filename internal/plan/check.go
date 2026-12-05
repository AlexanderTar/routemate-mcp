package plan

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Route statuses for a checked route.
const (
	RouteOK       = "ok"
	RouteDegraded = "degraded"
	RouteBlocked  = "blocked"
)

// nextDepartureLimit caps the departures reported for the first leg.
const nextDepartureLimit = 3

// NextDeparture is one upcoming departure for the first leg.
type NextDeparture struct {
	Line     string `json:"line"`
	Towards  string `json:"towards"`
	Expected string `json:"expected"`
}

// RouteCheck is the result of re-checking a planned route against fresh
// status: the worst outcome, which issues are new, how long the wait is,
// and whether to plan again.
type RouteCheck struct {
	Status          string           `json:"status"`
	NewIssues       []CondensedIssue `json:"new_issues"`
	OngoingIssues   []CondensedIssue `json:"ongoing_issues"`
	DelayMin        int              `json:"delay_min"`
	NextDepartures  []NextDeparture  `json:"next_departures"`
	SuggestReplan   bool             `json:"suggest_replan"`
	RetrievedAt     string           `json:"retrieved_at"`
	ValidForMinutes int              `json:"valid_for_minutes"`
	Confidence      string           `json:"confidence"`
}

// Checker re-checks route tokens against fresh status.
type Checker struct {
	Client *tfl.Client
	Now    func() time.Time
	// Stations resolves leg ends given as names or hub ids onto branch
	// sequences. Nil leaves those ends unplaceable, which blocks.
	Stations *ref.StationData
}

// NewChecker returns a Checker fetching through client.
func NewChecker(client *tfl.Client) *Checker {
	return &Checker{Client: client, Now: time.Now}
}

// now reports the checker time, honouring the test clock.
func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// CheckRoute re-fetches status for the token's legs and reports whether
// the route still holds. Future trips check ranged status over the trip
// span; trips within the hour check now-status. Fresh issues are split
// into new and ongoing against the snapshot the token carries. Only the
// status join runs again: station, lift, road and crowding feeds have no
// future form, and the plan-time snapshot already holds what they said.
func (c *Checker) CheckRoute(ctx context.Context, token RouteToken) (RouteCheck, error) {
	if len(token.Legs) == 0 {
		return RouteCheck{}, fmt.Errorf("plan: check_route needs a token with legs")
	}
	now := c.now()
	statuses, err := c.freshStatuses(ctx, token, now)
	if err != nil {
		return RouteCheck{}, err
	}
	joined := c.joinLegs(token, statuses)
	known := snapshots(token)
	var fresh []issues.Issue
	var newIssues, ongoing []CondensedIssue
	for _, leg := range joined {
		fresh = append(append(fresh, leg.issues...), leg.unplaced...)
	}
	for _, issue := range fresh {
		condensed := condenseIssue(issue)
		condensed.Line = issue.Line
		if slices.ContainsFunc(known, func(old TokenIssue) bool { return sameIssue(old, issue) }) {
			ongoing = append(ongoing, condensed)
		} else {
			newIssues = append(newIssues, condensed)
		}
	}
	departures, delay := c.firstRideDepartures(ctx, token, now)
	status := RouteOK
	if c.isBlocked(ctx, joined) {
		status = RouteBlocked
	} else if hasDisruption(fresh) {
		status = RouteDegraded
	}
	depart := token.Depart
	if depart.IsZero() {
		depart = earliestStart(token, now)
	}
	confidence, valid := ConfidenceFor(depart, now)
	return RouteCheck{
		Status:          status,
		NewIssues:       newIssues,
		OngoingIssues:   ongoing,
		DelayMin:        delay,
		NextDepartures:  departures,
		SuggestReplan:   status == RouteBlocked,
		RetrievedAt:     londonTime(now),
		ValidForMinutes: valid,
		Confidence:      confidence,
	}, nil
}

// freshStatuses fetches line status for the token's lines: now-status for
// trips within the hour, ranged status over the trip span after that.
func (c *Checker) freshStatuses(ctx context.Context, token RouteToken, now time.Time) ([]issues.LineStatus, error) {
	lines := distinctLines(token)
	if len(lines) == 0 {
		return nil, nil
	}
	if !token.Depart.IsZero() && token.Depart.After(now.Add(liveWindow)) {
		return issues.FetchWindow(ctx, c.Client, lines, earliestStart(token, now), latestEnd(token, now))
	}
	return issues.FetchNow(ctx, c.Client, lines)
}

// legFresh is one token leg with its fresh issues attached. Unplaced
// issues sit on a section of the line that cannot be compared with the
// leg's stops: they are reported like placed ones. One that stops travel
// blocks when the leg gives no from/to to place it, when its section
// names the leg's from or to, or when the section lies between them on
// the line's stop order; with from/to outside the section on the same
// side it only degrades.
type legFresh struct {
	leg           TokenLeg
	issues        []issues.Issue
	unplaced      []issues.Issue
	unplacedStops [][]string
}

// joinLegs attaches fresh statuses to every token leg: diversions for bus
// legs, line status for the rest. A leg given without its stops cannot be
// placed against affected sections, so every issue on its line applies,
// and those confined to a section are kept apart.
func (c *Checker) joinLegs(token RouteToken, statuses []issues.LineStatus) []legFresh {
	out := make([]legFresh, 0, len(token.Legs))
	for _, leg := range token.Legs {
		joined := issues.Leg{
			Line:      leg.Line,
			Direction: leg.Direction,
			Stops:     leg.Stops,
			Start:     leg.Start,
			End:       leg.End,
		}
		join := issues.JoinLeg
		if leg.Mode == "bus" {
			join = issues.JoinBusDiversion
		}
		if len(leg.Stops) > 0 {
			out = append(out, legFresh{leg: leg, issues: join(joined, statuses)})
			continue
		}
		whole, sectioned, stops := splitSections(statuses, leg.Direction)
		placed := join(joined, whole)
		var unplaced []issues.Issue
		var unplacedStops [][]string
		for i, status := range sectioned {
			for _, issue := range join(joined, []issues.LineStatus{status}) {
				unplaced = append(unplaced, issue)
				unplacedStops = append(unplacedStops, stops[i])
			}
		}
		out = append(out, legFresh{leg: leg, issues: placed, unplaced: unplaced, unplacedStops: unplacedStops})
	}
	return out
}

// splitSections separates line-wide statuses from those naming affected
// sections, which come back with the sections removed so they match any
// leg on the line. It also returns the affected stop ids for each
// sectioned status, so a leg with from/to can be placed against them.
// A section only in the other direction is dropped.
func splitSections(statuses []issues.LineStatus, direction string) (whole, sectioned []issues.LineStatus, stops [][]string) {
	for _, status := range statuses {
		if len(status.Routes) == 0 && len(status.Stops) == 0 {
			whole = append(whole, status)
			continue
		}
		if direction != "" && len(status.Routes) > 0 &&
			!slices.ContainsFunc(status.Routes, func(route issues.AffectedRoute) bool {
				return strings.EqualFold(route.Direction, direction)
			}) {
			continue
		}
		var ids []string
		for _, route := range status.Routes {
			ids = append(ids, route.StopIDs...)
		}
		ids = append(ids, status.Stops...)
		status.Routes, status.Stops = nil, nil
		sectioned = append(sectioned, status)
		stops = append(stops, ids)
	}
	return whole, sectioned, stops
}

// firstRideDepartures reads the next departures of the first leg that
// rides a line, from when the traveller reaches the platform, and the
// wait from the planned start. A ride starting past the live window has
// none: the arrivals feed only knows the next trains. A failing feed
// leaves departures empty rather than failing the check.
func (c *Checker) firstRideDepartures(ctx context.Context, token RouteToken, now time.Time) ([]NextDeparture, int) {
	i := slices.IndexFunc(token.Legs, func(leg TokenLeg) bool { return leg.Line != "" })
	if i < 0 || token.Legs[i].Start.After(now.Add(liveWindow)) {
		return nil, 0
	}
	ride := token.Legs[i]
	from := now
	if ride.Start.After(now) {
		from = ride.Start
	}
	deps, err := issues.FetchLineArrivals(ctx, c.Client, ride.Line, ride.From, ride.Direction, from)
	if err != nil || len(deps) == 0 {
		return nil, 0
	}
	var out []NextDeparture
	for _, dep := range deps[:min(nextDepartureLimit, len(deps))] {
		out = append(out, NextDeparture{Line: dep.Line, Towards: dep.Towards, Expected: londonTime(dep.Expected)})
	}
	delay := max(deps[0].Expected.Sub(ride.Start).Round(time.Minute), 0)
	return out, int(delay.Minutes())
}

// snapshots flattens the plan-time issue keys the token carries.
func snapshots(token RouteToken) []TokenIssue {
	var out []TokenIssue
	for _, leg := range token.Legs {
		out = append(out, leg.Issues...)
	}
	return out
}

// sameIssue matches a fresh issue to its snapshot: kind, line and place.
// Text and windows move between fetches; the three keys do not.
func sameIssue(old TokenIssue, fresh issues.Issue) bool {
	return old.Kind == fresh.Kind && old.Line == fresh.Line && old.Place == fresh.Place
}

// isBlocked reports whether the route cannot be travelled as planned,
// by the same rule the planner validates with. Placed issues block by
// that rule. Unplaced ones block when the leg gives no from/to to place
// them, when their section names the leg's from or to, or when the
// closed section lies between from and to on the line's stop order; with
// from/to outside the section on the same side they only degrade. Ends
// given as names or hub ids are first resolved onto a branch sequence
// through the station data; an end that still cannot be placed blocks,
// like a missing end.
func (c *Checker) isBlocked(ctx context.Context, joined []legFresh) bool {
	orders := map[string][][]string{}
	for _, leg := range joined {
		blocking := func(issue issues.Issue) bool {
			return blocksTravel(leg.leg.Mode, issue)
		}
		if slices.ContainsFunc(leg.issues, blocking) {
			return true
		}
		for i, issue := range leg.unplaced {
			if !blocking(issue) {
				continue
			}
			if leg.leg.From == "" && leg.leg.To == "" {
				return true
			}
			stops := []string{}
			if i < len(leg.unplacedStops) {
				stops = leg.unplacedStops[i]
			}
			sequences := c.orderFor(ctx, orders, leg.leg)
			from, fromOK := placeEnd(leg.leg.From, sequences, c.Stations)
			to, toOK := placeEnd(leg.leg.To, sequences, c.Stations)
			if !fromOK || !toOK {
				return true
			}
			if slices.ContainsFunc(stops, func(stop string) bool {
				return strings.EqualFold(stop, from) || strings.EqualFold(stop, to)
			}) {
				return true
			}
			if passesThrough(from, to, stops, sequences) {
				return true
			}
		}
	}
	return false
}

// placeEnd maps a leg end onto the stop id on a branch sequence the
// traveller boards or alights at: an exact sequence id stays itself, a
// hub id or station id maps through its hub, and a station name through
// the station data. The second value reports whether the end could be
// placed; a missing end never can.
func placeEnd(end string, sequences [][]string, stations *ref.StationData) (string, bool) {
	if end == "" {
		return "", false
	}
	for _, order := range sequences {
		if slices.ContainsFunc(order, func(stop string) bool { return strings.EqualFold(stop, end) }) {
			return end, true
		}
	}
	if stations == nil {
		return "", false
	}
	if hub := stations.Hub(end); hub != "" {
		for _, order := range sequences {
			for _, stop := range order {
				if stations.Hub(stop) == hub {
					return stop, true
				}
			}
		}
	}
	if hub, ok := stations.HubForName(end); ok {
		for _, order := range sequences {
			for _, stop := range order {
				if stations.Hub(stop) == hub {
					return stop, true
				}
			}
		}
	}
	return "", false
}

// orderFor returns the line's stop order for the leg's travel, fetched
// once per line and direction, one list per branch sequence. The backend
// names the travel order per direction, so a leg without one reads
// outbound first and falls back to inbound. A failed fetch comes back
// empty, keeping the endpoint-only rule.
func (c *Checker) orderFor(ctx context.Context, cache map[string][][]string, leg TokenLeg) [][]string {
	directions := []string{leg.Direction}
	if leg.Direction == "" {
		directions = []string{"outbound", "inbound"}
	}
	for _, direction := range directions {
		key := strings.ToLower(leg.Line) + "|" + strings.ToLower(direction)
		sequences, ok := cache[key]
		if !ok {
			sequences, _ = issues.FetchRouteSequences(ctx, c.Client, leg.Line, direction)
			cache[key] = sequences
		}
		for _, order := range sequences {
			if len(order) > 0 && containsBoth(order, leg.From, leg.To) {
				return sequences
			}
		}
	}
	// Fall back to the first fetched sequences, if any, so a partial
	// order can still place one end by the endpoint rule. A failed fetch
	// comes back empty, leaving the ends unplaceable, which blocks.
	for _, direction := range directions {
		if sequences := cache[strings.ToLower(leg.Line)+"|"+strings.ToLower(direction)]; len(sequences) > 0 {
			return sequences
		}
	}
	return nil
}

// containsBoth reports whether the order holds both stops.
func containsBoth(order []string, from, to string) bool {
	foundFrom, foundTo := false, false
	for _, stop := range order {
		if strings.EqualFold(stop, from) {
			foundFrom = true
		}
		if strings.EqualFold(stop, to) {
			foundTo = true
		}
	}
	return foundFrom && foundTo
}

// passesThrough reports whether travel from one end to the other must
// pass through the closed section: one branch sequence holds both ends
// and a closed stop lies between them on that branch, endpoints
// included. Ends on different branches share no track, so a closure
// elsewhere never blocks.
func passesThrough(from, to string, closed []string, sequences [][]string) bool {
	if from == "" || to == "" || len(closed) == 0 || len(sequences) == 0 {
		return false
	}
	for _, order := range sequences {
		index := make(map[string]int, len(order))
		for i, stop := range order {
			if _, ok := index[strings.ToUpper(stop)]; !ok {
				index[strings.ToUpper(stop)] = i
			}
		}
		fromIdx, ok := index[strings.ToUpper(from)]
		if !ok {
			continue
		}
		toIdx, ok := index[strings.ToUpper(to)]
		if !ok {
			continue
		}
		lo, hi := min(fromIdx, toIdx), max(fromIdx, toIdx)
		for _, stop := range closed {
			if at, ok := index[strings.ToUpper(stop)]; ok && at >= lo && at <= hi {
				return true
			}
		}
		return false
	}
	return false
}

// hasDisruption reports whether any fresh issue is worse than a notice.
func hasDisruption(fresh []issues.Issue) bool {
	for _, issue := range fresh {
		if issue.Severity == issues.SeverityBlocking ||
			issue.Severity == issues.SeverityMajor ||
			issue.Severity == issues.SeverityMinor {
			return true
		}
	}
	return false
}

// distinctLines lists the token's non-empty lines in first-seen order.
func distinctLines(token RouteToken) []string {
	var out []string
	seen := map[string]bool{}
	for _, leg := range token.Legs {
		if leg.Line == "" || seen[leg.Line] {
			continue
		}
		seen[leg.Line] = true
		out = append(out, leg.Line)
	}
	return out
}

// earliestStart returns the first leg's start, or now for an empty span.
func earliestStart(token RouteToken, now time.Time) time.Time {
	start := now
	for i, leg := range token.Legs {
		if i == 0 || leg.Start.Before(start) {
			start = leg.Start
		}
	}
	return start
}

// latestEnd returns the last leg's end, or now for an empty span.
func latestEnd(token RouteToken, now time.Time) time.Time {
	end := now
	for i, leg := range token.Legs {
		if i == 0 || leg.End.After(end) {
			end = leg.End
		}
	}
	return end
}
