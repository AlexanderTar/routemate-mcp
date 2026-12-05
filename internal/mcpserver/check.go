package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/plan"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// untimedLeg is how long an explicit leg given without an end is taken to
// last, to decide which issues apply to it.
const untimedLeg = 30 * time.Minute

type checkInput struct {
	RouteToken string     `json:"route_token,omitempty" jsonschema:"the route_token of a plan_journey option"`
	Legs       []checkLeg `json:"legs,omitempty" jsonschema:"only without a route_token: the legs of the route"`
	DepartAt   string     `json:"depart_at,omitempty" jsonschema:"check the route as if it left at this ISO 8601 time instead"`
}

type checkLeg struct {
	Mode      string `json:"mode" jsonschema:"tube, bus, dlr, elizabeth-line, overground, national-rail, walking, ..."`
	Line      string `json:"line,omitempty" jsonschema:"line id, e.g. northern, elizabeth, 38; needed to check a ride"`
	Direction string `json:"direction,omitempty" jsonschema:"inbound or outbound, when known"`
	From      string `json:"from,omitempty" jsonschema:"boarding station or stop id from find_places, for departures"`
	To        string `json:"to,omitempty"`
	Start     string `json:"start,omitempty" jsonschema:"ISO 8601 boarding time; default now"`
	End       string `json:"end,omitempty"`
}

type checkOutput struct {
	Attribution string `json:"attribution"`
	plan.RouteCheck
	StatusUnknownLines []string `json:"status_unknown_lines,omitempty" jsonschema:"lines whose running status cannot be read: ok does not cover them"`
}

func (t *tools) checkRoute(ctx context.Context, _ *mcp.CallToolRequest, in checkInput) (*mcp.CallToolResult, checkOutput, error) {
	var none checkOutput
	now := t.cfg.Now()
	token, err := t.route(in, now)
	if err != nil {
		return nil, none, err
	}
	if in.DepartAt != "" {
		at, err := ref.ParseQueryTime(in.DepartAt, now)
		if err != nil {
			return nil, none, fmt.Errorf("depart_at: %w", err)
		}
		shift := at.Sub(token.Depart)
		token.Depart, token.Arrive = at, token.Arrive.Add(shift)
		for i := range token.Legs {
			token.Legs[i].Start = token.Legs[i].Start.Add(shift)
			token.Legs[i].End = token.Legs[i].End.Add(shift)
		}
	}
	checker := plan.NewChecker(t.cfg.Client)
	checker.Now = t.cfg.Now
	// The status and departures behind the check are noted under reading,
	// so the answer is dated by its oldest live data and not called live
	// when any of it was served stale after a backend failure. Reference
	// answers never move the date.
	reading, used := tfl.WithLiveFreshness(ctx)
	// Leg ends given as names or hub ids resolve onto branch sequences
	// through the station data; without it they stay unplaceable. Route
	// ids carry stop lists that place without it, so the zip is only
	// loaded when an explicit leg end needs placing: during an outage the
	// stale zip would otherwise mark every check non-live.
	if needsStationData(token) {
		stations, _ := t.stations.Load(reading)
		checker.Stations = stations
	}
	checked, err := checker.CheckRoute(reading, token)
	if err != nil {
		// The backend's own error names the request, so it is not passed on.
		return nil, none, errors.New("line status could not be read: check each leg's line id, or retry in a minute")
	}

	nationalRail := false
	for _, leg := range token.Legs {
		nationalRail = nationalRail || leg.Mode == "national-rail"
	}
	dated := t.envelopeFor(used, checked.Confidence, checked.ValidForMinutes, nationalRail)
	checked.RetrievedAt, checked.ValidForMinutes, checked.Confidence =
		dated.RetrievedAt, dated.ValidForMinutes, dated.Confidence
	out := checkOutput{RouteCheck: checked, Attribution: dated.Attribution}
	for _, leg := range token.Legs {
		if leg.Mode != "national-rail" && leg.Mode != "cable-car" || leg.Line == "" {
			continue
		}
		reported := func(issue plan.CondensedIssue) bool { return issue.Line == leg.Line }
		if !slices.ContainsFunc(checked.NewIssues, reported) && !slices.ContainsFunc(checked.OngoingIssues, reported) &&
			!slices.Contains(out.StatusUnknownLines, leg.Line) {
			out.StatusUnknownLines = append(out.StatusUnknownLines, leg.Line)
		}
	}
	return nil, out, nil
}

// route is the route to check: the signed token, or else the explicit
// legs.
func (t *tools) route(in checkInput, now time.Time) (plan.RouteToken, error) {
	var none plan.RouteToken
	switch {
	case in.RouteToken != "" && len(in.Legs) > 0:
		return none, errors.New("give either route_token or legs, not both")
	case in.RouteToken != "":
		token, err := t.tokens.Lookup(in.RouteToken, now)
		if err != nil {
			return none, fmt.Errorf("%w. Pass the route as legs instead, or plan it again with plan_journey", err)
		}
		return token, nil
	case !slices.ContainsFunc(in.Legs, func(leg checkLeg) bool { return leg.Line != "" }):
		return none, errors.New("nothing to check: give route_token, or legs with at least one line")
	}
	token := plan.RouteToken{}
	next := now
	if in.DepartAt != "" {
		at, err := ref.ParseQueryTime(in.DepartAt, now)
		if err != nil {
			return none, fmt.Errorf("depart_at: %w", err)
		}
		next = at
	}
	for i, leg := range in.Legs {
		start, err := ref.ParseQueryTime(leg.Start, next)
		if err != nil {
			return none, fmt.Errorf("legs[%d].start: %w", i, err)
		}
		end, err := ref.ParseQueryTime(leg.End, start.Add(untimedLeg))
		if err != nil {
			return none, fmt.Errorf("legs[%d].end: %w", i, err)
		}
		next = end
		token.Legs = append(token.Legs, plan.TokenLeg{
			Mode:      strings.ToLower(leg.Mode),
			Line:      strings.ToLower(strings.TrimSpace(leg.Line)),
			Direction: leg.Direction,
			From:      leg.From,
			To:        leg.To,
			Start:     start,
			End:       end,
		})
	}
	token.Depart, token.Arrive = token.Legs[0].Start, next
	return token, nil
}

// needsStationData reports whether the route needs the station data zip:
// explicit legs carry no stop list, so a from or to can only be placed
// through it. Tokens minted by plan_journey carry their stops and place
// without it.
func needsStationData(token plan.RouteToken) bool {
	for _, leg := range token.Legs {
		if len(leg.Stops) == 0 && (leg.From != "" || leg.To != "") {
			return true
		}
	}
	return false
}
