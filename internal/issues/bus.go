package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// StopClosure is one closed bus stop: the individual stop, its pair, and
// the window the closure covers.
type StopClosure struct {
	Atco        string
	Pair        string
	Name        string
	Description string
	Validity    ref.Span
}

// JoinBusDiversion attaches bus disruptions to the leg through the shared
// section and window rules: only real diversion entries become
// bus_diversion, and an entry listing directions still needs the leg's
// direction to match. Other disruptions on the bus line keep the backend
// text and the line status kind. A diverted bus still runs, so diversions
// join as minor: the validator lifts one to major when the leg boards or
// alights at a stop its own diversion lists as not served.
func JoinBusDiversion(leg Leg, statuses []LineStatus) []Issue {
	var out []Issue
	for _, status := range statuses {
		joined := JoinLeg(leg, []LineStatus{status})
		for i := range joined {
			if isDiversion(status) {
				joined[i].Kind = KindBusDiversion
				joined[i].Severity = SeverityMinor
			}
		}
		out = append(out, joined...)
	}
	return out
}

// isDiversion reports whether a bus line status is a diversion: diversions
// arrive as severity 0 "Special Service", while delays and suspensions
// carry their own severity.
func isDiversion(status LineStatus) bool {
	return status.Severity == 0
}

// JoinStopClosures attaches bus stop closures to the leg: the closed
// individual stop must be on the leg's route in the leg's direction, and
// the closure window must cover the time on the leg. Leg stops holding
// pair ids resolve through pairChildren against routeStops (the stops in
// travel order for the leg's direction): a closure of the other stop of
// the same pair does not flag the leg. A closure at the boarding or
// alighting stop is major; one at a stop passed through is minor.
func JoinStopClosures(leg Leg, closures []StopClosure, routeStops []string, pairChildren map[string][]string) []Issue {
	resolved := resolveLegStops(leg.Stops, routeStops, pairChildren)
	boarding, alighting := resolveEnds(leg, routeStops, pairChildren)
	var out []Issue
	for _, closure := range closures {
		if !slices.Contains(resolved, closure.Atco) {
			continue
		}
		if !closure.Validity.Overlaps(leg.Start, leg.End) {
			continue
		}
		severity := SeverityMinor
		if boarding != "" && closure.Atco == boarding {
			severity = SeverityMajor
		}
		if alighting != "" && closure.Atco == alighting {
			severity = SeverityMajor
		}
		out = append(out, Issue{
			Severity: severity,
			Kind:     KindBusStopClosure,
			Text:     closure.Description,
			Line:     leg.Line,
			Place:    closure.Name,
			Validity: closure.Validity,
		})
	}
	return out
}

// resolveEnds resolves the leg's own first and last stops to the
// individual stops served in the leg's direction. An unresolvable pair
// resolves to nothing, so a stop the leg only passes never promotes to
// major on the back of an unknown boarding stop.
func resolveEnds(leg Leg, routeStops []string, pairChildren map[string][]string) (boarding, alighting string) {
	if len(leg.Stops) == 0 {
		return "", ""
	}
	return resolveOne(leg.Stops[0], routeStops, pairChildren),
		resolveOne(leg.Stops[len(leg.Stops)-1], routeStops, pairChildren)
}

// resolveOne resolves one leg stop the way resolveLegStops does: a pair
// resolves through its children against the route, anything else passes
// through, and an unresolvable pair resolves to nothing.
func resolveOne(stop string, routeStops []string, pairChildren map[string][]string) string {
	children, ok := pairChildren[stop]
	if !ok {
		return stop
	}
	if resolved, ok := ResolveStopPair(children, routeStops); ok {
		return resolved
	}
	return ""
}

// resolveLegStops maps each leg stop to the individual stop served in the
// leg's direction: pair ids resolve through pairChildren against
// routeStops, individual ids pass through, and unresolvable pairs drop
// out so the other stop of the pair cannot flag the leg.
func resolveLegStops(legStops, routeStops []string, pairChildren map[string][]string) []string {
	var out []string
	for _, stop := range legStops {
		children, ok := pairChildren[stop]
		if !ok {
			out = append(out, stop)
			continue
		}
		if resolved, ok := ResolveStopPair(children, routeStops); ok {
			out = append(out, resolved)
		}
	}
	return out
}

// FetchBusClosures returns the current bus stop closures.
func FetchBusClosures(ctx context.Context, client *tfl.Client) ([]StopClosure, error) {
	resp, err := client.Get(ctx, "/StopPoint/Mode/bus/Disruption")
	if err != nil {
		return nil, fmt.Errorf("issues: bus closures: %w", err)
	}
	return parseStopClosures(resp.Body)
}

// closurePayload mirrors one backend disrupted point.
type closurePayload struct {
	AtcoCode        string `json:"atcoCode"`
	StationAtcoCode string `json:"stationAtcoCode"`
	CommonName      string `json:"commonName"`
	Description     string `json:"description"`
	FromDate        string `json:"fromDate"`
	ToDate          string `json:"toDate"`
}

func parseStopClosures(body []byte) ([]StopClosure, error) {
	var items []closurePayload
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("issues: bus closures: %w", err)
	}
	var out []StopClosure
	for _, item := range items {
		if item.AtcoCode == "" {
			continue
		}
		span, err := ref.ParseSpan(item.FromDate, item.ToDate)
		if err != nil {
			continue
		}
		out = append(out, StopClosure{
			Atco:        item.AtcoCode,
			Pair:        item.StationAtcoCode,
			Name:        item.CommonName,
			Description: item.Description,
			Validity:    span,
		})
	}
	return out, nil
}

// FetchRouteSequences returns the stop ids on a line's route in one
// direction, one list per branch sequence in travel order. TfL returns
// one sequence per branch on branched lines, so callers that place a
// trip must test each branch on its own. The planner capitalises
// directions while the backend lower-cases them.
func FetchRouteSequences(ctx context.Context, client *tfl.Client, lineID, direction string) ([][]string, error) {
	resp, err := client.Get(ctx, "/Line/"+url.PathEscape(lineID)+"/Route/Sequence/"+url.PathEscape(strings.ToLower(direction)))
	if err != nil {
		return nil, fmt.Errorf("issues: route sequence: %w", err)
	}
	var payload struct {
		Sequences []struct {
			Stops []struct {
				ID string `json:"id"`
			} `json:"stopPoint"`
		} `json:"stopPointSequences"`
		Stations []struct {
			ID string `json:"id"`
		} `json:"stations"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, fmt.Errorf("issues: route sequence: %w", err)
	}
	var out [][]string
	for _, seq := range payload.Sequences {
		var branch []string
		for _, stop := range seq.Stops {
			if stop.ID != "" {
				branch = append(branch, stop.ID)
			}
		}
		if len(branch) > 0 {
			out = append(out, branch)
		}
	}
	if len(out) == 0 {
		var stations []string
		for _, station := range payload.Stations {
			if station.ID != "" {
				stations = append(stations, station.ID)
			}
		}
		if len(stations) > 0 {
			out = [][]string{stations}
		}
	}
	return out, nil
}

// FetchRouteStops returns the stop ids on a line's route in one direction,
// in travel order, flattened across branch sequences.
func FetchRouteStops(ctx context.Context, client *tfl.Client, lineID, direction string) ([]string, error) {
	sequences, err := FetchRouteSequences(ctx, client, lineID, direction)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, branch := range sequences {
		out = append(out, branch...)
	}
	return out, nil
}

// FetchPairChildren returns the individual stop ids grouped under a stop
// pair.
func FetchPairChildren(ctx context.Context, client *tfl.Client, pairID string) ([]string, error) {
	resp, err := client.Get(ctx, "/StopPoint/"+url.PathEscape(pairID))
	if err != nil {
		return nil, fmt.Errorf("issues: stop pair: %w", err)
	}
	var payload struct {
		Children []struct {
			ID string `json:"id"`
		} `json:"children"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, fmt.Errorf("issues: stop pair: %w", err)
	}
	var out []string
	for _, child := range payload.Children {
		if child.ID != "" {
			out = append(out, child.ID)
		}
	}
	return out, nil
}

// lookupLimit bounds the stop lookups in flight at once: enough to hide the
// latency of each, few enough to leave the request quota to other callers.
const lookupLimit = 8

// FetchEach looks several keys up at once, a few at a time. Each lookup is
// its own request, so it is cached and gated like any other. A key whose
// lookup fails is left out.
func FetchEach[K comparable](keys []K, fetch func(K) ([]string, error)) map[K][]string {
	var (
		mu    sync.Mutex
		group errgroup.Group
		out   = make(map[K][]string, len(keys))
	)
	group.SetLimit(lookupLimit)
	for _, key := range keys {
		group.Go(func() error {
			if got, err := fetch(key); err == nil {
				mu.Lock()
				defer mu.Unlock()
				out[key] = got
			}
			return nil
		})
	}
	_ = group.Wait() // no lookup reports an error
	return out
}

// ResolveStopPair resolves a stop pair to the stop on the leg's route and
// direction: the first route stop that is one of the pair's children, in
// travel order.
func ResolveStopPair(pairChildren, routeStops []string) (string, bool) {
	for _, stop := range routeStops {
		if slices.Contains(pairChildren, stop) {
			return stop, true
		}
	}
	return "", false
}
