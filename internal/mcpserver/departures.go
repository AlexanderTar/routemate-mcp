package mcpserver

import (
	"cmp"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/plan"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

const (
	defaultDepartures = 8
	maxDepartures     = 20
	// departureValidMin is how long a live board is worth reading.
	departureValidMin = 1
	// maxBoards bounds the boards read for one interchange or stop pair.
	maxBoards = 6
)

type departuresInput struct {
	Stop    string `json:"stop" jsonschema:"stop or station id from find_places"`
	Line    string `json:"line,omitempty" jsonschema:"only this line id, e.g. northern, elizabeth, 133"`
	Towards string `json:"towards,omitempty" jsonschema:"only departures whose destination contains this text"`
	Limit   int    `json:"limit,omitzero" jsonschema:"most departures to return, 1 to 20 (default 8)"`
}

type departure struct {
	Line     string `json:"line"`
	Towards  string `json:"towards,omitempty"`
	Platform string `json:"platform,omitempty" jsonschema:"platform name, or the stop letter for a bus"`
	Expected string `json:"expected"`
	Minutes  int    `json:"minutes" jsonschema:"whole minutes from now"`
}

type departuresOutput struct {
	envelope
	Departures []departure `json:"departures"`
	Note       string      `json:"note,omitempty" jsonschema:"why there are no departures"`
}

func (t *tools) getDepartures(ctx context.Context, _ *mcp.CallToolRequest, in departuresInput) (*mcp.CallToolResult, departuresOutput, error) {
	var none departuresOutput
	stop := strings.TrimSpace(in.Stop)
	if stop == "" {
		return nil, none, errors.New("stop is empty: give a stop or station id from find_places")
	}
	limit := cmp.Or(in.Limit, defaultDepartures)
	if limit < 1 || limit > maxDepartures {
		return nil, none, fmt.Errorf("limit %d is out of range: give 1 to %d", in.Limit, maxDepartures)
	}
	now := t.cfg.Now()
	boards, used := tfl.WithFreshness(ctx)
	due, err := t.board(ctx, boards, stop, now)
	switch {
	case errors.Is(err, tfl.ErrUnavailable):
		return nil, none, errors.New("live departures are unavailable: retry in a minute")
	case err != nil:
		return nil, none, fmt.Errorf("no departure board for stop %q: give a stop or station id from find_places", stop)
	}

	line, towards := strings.TrimSpace(in.Line), strings.ToLower(strings.TrimSpace(in.Towards))
	out := departuresOutput{Departures: []departure{}}
	var lines []string
	for _, dep := range due {
		lines = append(lines, dep.Line)
		if line != "" && !strings.EqualFold(dep.Line, line) {
			continue
		}
		if !strings.Contains(strings.ToLower(dep.Towards+"\n"+dep.Destination), towards) {
			continue
		}
		if len(out.Departures) < limit {
			out.Departures = append(out.Departures, departure{
				Line:     dep.Line,
				Towards:  cmp.Or(dep.Towards, dep.Destination),
				Platform: dep.Platform,
				Expected: londonNow(dep.Expected),
				Minutes:  int(dep.Expected.Sub(now) / time.Minute),
			})
		}
	}
	switch {
	case len(due) == 0:
		out.Note = "No live departures: none are due soon, or this stop has no live predictions (National Rail and the cable car have none). " +
			"For buses, give the stop's own id from find_places."
	case len(out.Departures) == 0:
		slices.Sort(lines)
		out.Note = fmt.Sprintf("Nothing due matches line %q and towards %q. Lines due here: %s.",
			line, in.Towards, strings.Join(slices.Compact(lines), ", "))
	}
	out.envelope = t.envelopeFor(used, plan.ConfidenceLive, departureValidMin, false)
	return nil, out, nil
}

// board reads the departures due at a stop, soonest first. Interchanges
// and stop pairs have no board of their own, so theirs are the boards of
// the stations or stops inside them. Only the boards are read under
// boards, so only they date the answer.
func (t *tools) board(ctx, boards context.Context, stop string, now time.Time) ([]issues.Departure, error) {
	due, err := issues.FetchStopArrivals(boards, t.cfg.Client, stop, now)
	if err != nil || len(due) > 0 || !strings.HasPrefix(stop, "HUB") && !strings.HasPrefix(stop, "490G") {
		return due, err
	}
	inside, err := t.boardsInside(ctx, stop)
	if err != nil {
		return nil, err
	}
	for _, id := range inside {
		more, err := issues.FetchStopArrivals(boards, t.cfg.Client, id, now)
		if err != nil {
			return nil, err
		}
		due = append(due, more...)
	}
	slices.SortStableFunc(due, func(a, b issues.Departure) int { return a.Expected.Compare(b.Expected) })
	return due, nil
}

// boardsInside lists the ids with their own boards under an interchange
// (its rail, tram and river stations) or a bus stop pair (its stops).
func (t *tools) boardsInside(ctx context.Context, id string) ([]string, error) {
	resp, err := t.cfg.Client.Get(ctx, "/StopPoint/"+url.PathEscape(id))
	if err != nil {
		return nil, err
	}
	var record struct {
		Children []struct {
			ID string `json:"id"`
		} `json:"children"`
	}
	if err := json.Unmarshal(resp.Body, &record); err != nil {
		return nil, fmt.Errorf("stop record: %w", err)
	}
	prefixes := []string{"940G", "910G", "930G"}
	if strings.HasPrefix(id, "490G") {
		prefixes = []string{"490"}
	}
	var out []string
	for _, child := range record.Children {
		if len(out) < maxBoards && slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(child.ID, p) }) {
			out = append(out, child.ID)
		}
	}
	return out, nil
}
