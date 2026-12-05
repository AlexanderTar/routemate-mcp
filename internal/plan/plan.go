package plan

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Planner turns one caller request into enriched options: one journey
// call, then every issue feed joined to each leg in parallel.
type Planner struct {
	Client   *tfl.Client
	Stations *ref.StationData
	Now      func() time.Time
}

// NewPlanner returns a Planner fetching through client.
func NewPlanner(client *tfl.Client) *Planner {
	return &Planner{Client: client, Now: time.Now}
}

// Plan fetches, enriches and validates one trip. With no optimise,
// balanced or cheapest it asks for the least-time and least-interchange
// journeys together (plus least-walking when walking matters), through
// the same cached client, limiter and caller budget as a single call,
// then merges the answers without repeat routes.
func (p *Planner) Plan(ctx context.Context, from, to string, prefs Preferences, times Times, callOpts CallOptions) (Result, error) {
	queries, err := BuildQueries(from, to, prefs, times, callOpts, p.now())
	if err != nil {
		return Result{}, err
	}
	query := queries[0]
	type fetched struct {
		options []Option
		err     error
	}
	results := make([]fetched, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Go(func() {
			resp, err := p.Client.Get(ctx, q.Path)
			if err != nil {
				results[i] = fetched{err: err}
				return
			}
			options, err := parseJourneyResults(resp.Body)
			results[i] = fetched{options: options, err: err}
		})
	}
	wg.Wait()
	var options []Option
	var firstErr error
	journeyFailed := false
	seen := map[string]bool{}
	for _, result := range results {
		if result.err != nil {
			journeyFailed = true
			if firstErr == nil {
				firstErr = result.err
			}
			continue
		}
		// Merge without repeat routes: a route already seen in an
		// earlier answer is skipped even when its departure differs,
		// while repeat departures inside one answer are kept.
		for _, option := range result.options {
			if seen[routeKey(option)] {
				continue
			}
			options = append(options, option)
		}
		for _, option := range result.options {
			seen[routeKey(option)] = true
		}
	}
	if len(options) == 0 {
		if firstErr != nil {
			return Result{}, firstErr
		}
		// Both answers came back empty: keep the echo and notes the
		// single-call path returned, rather than an empty result.
	}
	statuses, degraded := p.enrich(ctx, options)
	window, err := ref.NormaliseWindow(times.DepartAt, times.ArriveBy, p.now())
	if err != nil {
		return Result{}, err
	}
	validated, notice := validateRanked(options, window, prefs.Optimise, callOpts.MaxOptions)
	notes := silenceNotes(statuses, validated, from, to)
	if journeyFailed {
		// One ranking was unavailable, so the answer is narrower than
		// asked for. Name it as degraded so "no issues" is not read as
		// "no data", and note the gap alongside any window notice.
		degraded = append(degraded, "journey")
		slices.Sort(degraded)
		degraded = slices.Compact(degraded)
		partial := "One journey ranking was unavailable, so options may be narrower."
		if notice == "" {
			notice = partial
		} else {
			notice = notice + " " + partial
		}
	}
	return Result{Options: validated, Notes: notes, Degraded: degraded, Notice: notice, Applied: query.Applied}, nil
}

// now reports the planner time, honouring the test clock.
func (p *Planner) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// planClock adapts the planner clock to the issue feeds.
type planClock struct {
	now func() time.Time
}

func (c planClock) Now() time.Time                         { return c.now() }
func (c planClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// feeds holds one enrichment round: every feed fetched in parallel, each
// failure degrading to no data from that feed rather than failing the plan.
// Failed feeds are named so the caller can tell "no issues" from "no data".
type feeds struct {
	statuses    []issues.LineStatus
	stations    []issues.StationDisruption
	lifts       []issues.LiftOutage
	busClosures []issues.StopClosure
	roads       []issues.RoadDisruption
	typical     map[string]*issues.Typical
	routes      map[busRoute][]string // stops on each bus route used
	pairs       map[string][]string   // children of each bus stop pair used
	crowd       *issues.CrowdCache
	degraded    []string
}

// enrich joins every feed to each leg and returns the window statuses for
// the silence notes plus the feeds that failed. Feed fetches fan out; the
// joins run afterwards because they combine several feeds per leg.
func (p *Planner) enrich(ctx context.Context, options []Option) ([]issues.LineStatus, []string) {
	if len(options) == 0 {
		return nil, nil
	}
	spanStart, spanEnd := options[0].Depart, options[0].Arrive
	lines := map[string]bool{}
	stations := map[string]bool{}
	for _, option := range options {
		if option.Depart.Before(spanStart) {
			spanStart = option.Depart
		}
		if option.Arrive.After(spanEnd) {
			spanEnd = option.Arrive
		}
		for _, leg := range option.Legs {
			if leg.Line != "" && (slices.Contains(issues.RailLines, leg.Line) || leg.Mode == "bus") {
				lines[leg.Line] = true
			}
			for _, stop := range leg.Stops {
				if isStationID(stop) {
					stations[stop] = true
				}
			}
		}
	}

	var (
		fed feeds
		mu  sync.Mutex
		wg  sync.WaitGroup
	)
	keep := func(set func(*feeds)) {
		mu.Lock()
		defer mu.Unlock()
		set(&fed)
	}
	fail := func(name string) {
		keep(func(f *feeds) { f.degraded = append(f.degraded, name) })
	}
	wg.Go(func() {
		if statuses, err := p.lineStatuses(ctx, lines, spanStart, spanEnd); err == nil {
			keep(func(f *feeds) { f.statuses = statuses })
		} else {
			fail("line_status")
		}
	})
	wg.Go(func() {
		if disruptions, err := issues.FetchStationDisruptions(ctx, p.Client, stationIDs(stations)); err == nil {
			keep(func(f *feeds) { f.stations = disruptions })
		} else {
			fail("station_disruption")
		}
	})
	wg.Go(func() {
		if outages, err := p.liftOutages(ctx); err == nil {
			keep(func(f *feeds) { f.lifts = outages })
		} else {
			fail("lift")
		}
	})
	wg.Go(func() {
		closures, err := issues.FetchBusClosures(ctx, p.Client)
		if err != nil {
			fail("bus_closure")
			return
		}
		if len(closures) == 0 {
			return
		}
		routes, pairs := p.busStops(ctx, options, closures)
		keep(func(f *feeds) { f.busClosures, f.routes, f.pairs = closures, routes, pairs })
	})
	wg.Go(func() {
		if disruptions, err := issues.FetchRoadDisruptions(ctx, p.Client); err == nil {
			keep(func(f *feeds) { f.roads = disruptions })
		} else {
			fail("road")
		}
	})
	// Typical crowding joins the fan-out too, once per station: street and
	// bus stops have no crowding data, and a station without data fails
	// every option that touches it when fetched per option.
	wg.Go(func() {
		typical := map[string]*issues.Typical{}
		for _, station := range crowdingStations(options) {
			if reading, err := issues.FetchTypical(ctx, p.Client, station); err == nil {
				typical[station] = reading
			}
		}
		keep(func(f *feeds) { f.typical = typical })
	})
	wg.Wait()

	now := p.now()
	fed.crowd = issues.NewCrowdCache(p.Client, planClock{now: p.now})
	slices.Sort(fed.degraded)

	for i := range options {
		p.joinOption(ctx, &options[i], &fed, now)
	}
	return fed.statuses, fed.degraded
}

// lineStatuses fetches planned and live statuses over the trip span for
// every rail line plus the bus lines the options use. Closed lines the
// planner routed around are absent from the options, so fetching only used
// lines would hide exactly the closures the silence notes must explain.
func (p *Planner) lineStatuses(ctx context.Context, lines map[string]bool, start, end time.Time) ([]issues.LineStatus, error) {
	var bus []string
	for line := range lines {
		if !slices.Contains(issues.RailLines, line) {
			bus = append(bus, line)
		}
	}
	slices.Sort(bus)
	ids := append(slices.Clone(issues.RailLines), bus...)
	return issues.FetchWindow(ctx, p.Client, ids, start, end)
}

// crowdingStations lists the boarding, alighting and interchange stations
// across every option once: only station records carry crowding data.
func crowdingStations(options []Option) []string {
	seen := map[string]bool{}
	var out []string
	for _, option := range options {
		for _, station := range boundaryStations(option) {
			if station == "" || seen[station] || !isStationID(station) {
				continue
			}
			seen[station] = true
			out = append(out, station)
		}
	}
	return out
}

// liftOutages merges both lift feeds: area rows carry the line-narrowing
// codes the fault records lack.
func (p *Planner) liftOutages(ctx context.Context) ([]issues.LiftOutage, error) {
	outages, err := issues.FetchLiftOutages(ctx, p.Client)
	if err != nil {
		return nil, err
	}
	areas, err := issues.FetchLiftAreaOutages(ctx, p.Client)
	if err != nil {
		return outages, nil
	}
	return append(outages, areas...), nil
}

// stationIDs orders the stops for one batched disruption fetch.
func stationIDs(stations map[string]bool) []string {
	ids := make([]string, 0, len(stations))
	for station := range stations {
		ids = append(ids, station)
	}
	slices.Sort(ids)
	return ids
}

// boundaryStations lists the boarding, alighting and interchange stations
// of one option: the stations whose issues weigh fully.
func boundaryStations(option Option) []string {
	var out []string
	seen := map[string]bool{}
	for _, leg := range option.Legs {
		for _, stop := range []string{leg.From, leg.To} {
			if stop == "" || seen[stop] {
				continue
			}
			seen[stop] = true
			out = append(out, stop)
		}
	}
	return out
}

// isStationID reports whether a stop id addresses a station record rather
// than a street stop: the station feed only knows station records.
func isStationID(id string) bool {
	return strings.HasPrefix(id, "940") || strings.HasPrefix(id, "910")
}

// legStations lists the boarding and alighting stations of one leg for the
// crowding join, with the names the legs were planned with. Street and bus
// stops have no crowding data, so asking about them only spends requests.
func legStations(leg Leg) []issues.StationStop {
	var out []issues.StationStop
	if isStationID(leg.From) {
		out = append(out, issues.StationStop{ID: leg.From, Name: leg.BoardingStop})
	}
	if isStationID(leg.To) && leg.To != leg.From {
		out = append(out, issues.StationStop{ID: leg.To, Name: leg.AlightingStop})
	}
	return out
}

// joinOption attaches every feed to each leg of one option.
func (p *Planner) joinOption(ctx context.Context, option *Option, feeds *feeds, now time.Time) {
	boundaries := boundaryStations(*option)
	for i := range option.Legs {
		leg := &option.Legs[i]
		joined := issues.Leg{
			Line:      leg.Line,
			Direction: leg.Direction,
			Stops:     leg.Stops,
			Start:     leg.Start,
			End:       leg.End,
		}
		if leg.Mode == "bus" {
			leg.Issues = append(leg.Issues, issues.JoinBusDiversion(joined, feeds.statuses)...)
			leg.Issues = append(leg.Issues, joinStopClosures(joined, feeds)...)
		} else {
			leg.Issues = append(leg.Issues, issues.JoinLeg(joined, feeds.statuses)...)
		}
		leg.Issues = append(leg.Issues, issues.JoinStationIssues(joined, feeds.stations, boundaries)...)
		leg.Issues = append(leg.Issues, issues.JoinLiftIssues(joined, feeds.lifts, p.Stations, now, boundaries)...)
		if path, err := issues.ParseLegPath(leg.Path); err == nil {
			leg.Issues = append(leg.Issues, issues.JoinRoadWorks(joined, path, feeds.roads)...)
		}
		leg.Issues = append(leg.Issues, issues.JoinCrowding(ctx, joined, legStations(*leg), feeds.typical, feeds.crowd, now)...)
	}
}

// londonPair starts the id of a London bus stop pair. The closure feed names
// the pair of every closed stop that has one.
const londonPair = "490G"

// busRoute names one direction of a bus line.
type busRoute struct{ line, direction string }

func routeOf(line, direction string) busRoute {
	return busRoute{line: line, direction: strings.ToLower(direction)}
}

// busStops looks up what the stop closure join needs for every bus leg: the
// stops on its route, then the children of the leg stops that are not on it,
// several at a time. A stop pair no closure names holds no closed stop, so
// looking it up could not add an issue.
func (p *Planner) busStops(ctx context.Context, options []Option, closures []issues.StopClosure) (map[busRoute][]string, map[string][]string) {
	shut := map[string]bool{}
	for _, closure := range closures {
		shut[closure.Pair] = true
	}
	var legs []Leg
	var wanted []busRoute
	for _, option := range options {
		for _, leg := range option.Legs {
			if leg.Mode != "bus" {
				continue
			}
			legs = append(legs, leg)
			if route := routeOf(leg.Line, leg.Direction); !slices.Contains(wanted, route) {
				wanted = append(wanted, route)
			}
		}
	}
	routes := issues.FetchEach(wanted, func(route busRoute) ([]string, error) {
		return issues.FetchRouteStops(ctx, p.Client, route.line, route.direction)
	})
	var stops []string
	for _, leg := range legs {
		route, ok := routes[routeOf(leg.Line, leg.Direction)]
		if !ok {
			continue
		}
		for _, stop := range leg.Stops {
			if strings.HasPrefix(stop, londonPair) && !shut[stop] {
				continue
			}
			if !slices.Contains(route, stop) && !slices.Contains(stops, stop) {
				stops = append(stops, stop)
			}
		}
	}
	pairs := issues.FetchEach(stops, func(stop string) ([]string, error) {
		return issues.FetchPairChildren(ctx, p.Client, stop)
	})
	return routes, pairs
}

// joinStopClosures resolves the leg's stops onto its route before matching
// closures. An unreachable route feed skips the join rather than failing
// the plan.
func joinStopClosures(leg issues.Leg, fed *feeds) []issues.Issue {
	route, ok := fed.routes[routeOf(leg.Line, leg.Direction)]
	if !ok {
		return nil
	}
	children := map[string][]string{}
	for _, stop := range leg.Stops {
		// Another leg may have needed the children of a stop this route
		// serves itself.
		if resolved, ok := fed.pairs[stop]; ok && !slices.Contains(route, stop) {
			children[stop] = resolved
		}
	}
	return issues.JoinStopClosures(leg, fed.busClosures, route, children)
}
