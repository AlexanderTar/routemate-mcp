package mcpserver

import (
	"cmp"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/plan"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// modeLines lists the line ids of the modes whose lines are fixed. Published
// works can only be asked for by line, so only these modes have a window.
var modeLines = map[string][]string{
	"tube": {"bakerloo", "central", "circle", "district", "hammersmith-city", "jubilee",
		"metropolitan", "northern", "piccadilly", "victoria", "waterloo-city"},
	"dlr":            {"dlr"},
	"elizabeth-line": {"elizabeth"},
	"overground":     {"liberty", "lioness", "mildmay", "suffragette", "weaver", "windrush"},
	"tram":           {"tram"},
}

// otherModes are the modes whose lines are only known to the backend.
var otherModes = []string{"bus", "river-bus", "cable-car", "national-rail"}

const (
	maxStatusLines = 30
	// linesBudget is the most the line entries of one answer may take, in
	// bytes: about 1,400 tokens. longReason is what a reason is cut to when
	// the full texts do not fit.
	linesBudget = 5600
	longReason  = 160
	maxSections = 3
)

type statusInput struct {
	Lines         []string `json:"lines,omitempty" jsonschema:"line ids, e.g. victoria, elizabeth, windrush, 133; default every rail line"`
	Modes         []string `json:"modes,omitempty" jsonschema:"tube, dlr, elizabeth-line, overground, tram, bus, river-bus, cable-car, national-rail; with from or to, bus and national-rail need line ids in lines"`
	From          string   `json:"from,omitempty" jsonschema:"date or ISO 8601 time to look at published works from; default now"`
	To            string   `json:"to,omitempty" jsonschema:"end of that window; default the end of the from day"`
	OnlyDisrupted bool     `json:"only_disrupted,omitzero" jsonschema:"leave out lines with a good service"`
}

type statusWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type lineState struct {
	Line     string         `json:"line"`
	Severity string         `json:"severity,omitempty" jsonschema:"blocking, major, minor or info; absent for a good service"`
	Status   string         `json:"status"`
	Reason   string         `json:"reason,omitempty"`
	Validity []statusWindow `json:"validity,omitempty"`
	Affected []string       `json:"affected,omitempty" jsonschema:"affected sections, station to station"`
}

type networkNotice struct {
	Headline string `json:"headline"`
	Text     string `json:"text,omitempty"`
	URL      string `json:"url,omitempty"`
	From     string `json:"from"`
	To       string `json:"to"`
}

type statusOutput struct {
	envelope
	Lines              []lineState     `json:"lines"`
	StatusUnknownLines []string        `json:"status_unknown_lines,omitempty" jsonschema:"lines whose status cannot be read: not a good service"`
	MoreDisrupted      []string        `json:"more_disrupted_lines,omitempty" jsonschema:"disrupted lines that did not fit: ask for them by id"`
	GoodOmitted        int             `json:"good_lines_omitted,omitzero" jsonschema:"lines with a good service that did not fit"`
	Notices            []networkNotice `json:"notices"`
	NoticesUnavailable bool            `json:"notices_unavailable,omitzero" jsonschema:"network-wide notices could not be read"`
	Note               string          `json:"note,omitempty"`
}

// statusQuery is a checked request: the lines named, the modes to ask for
// whole, and the window, zero for now.
type statusQuery struct {
	lines, modes []string
	start, end   time.Time
}

func (q statusQuery) window() bool { return !q.start.IsZero() }

func (t *tools) getLineStatus(ctx context.Context, _ *mcp.CallToolRequest, in statusInput) (*mcp.CallToolResult, statusOutput, error) {
	var none statusOutput
	now := t.cfg.Now()
	query, err := parseStatusQuery(in, now)
	if err != nil {
		return nil, none, err
	}
	reading, used := tfl.WithFreshness(ctx)
	statuses, err := t.statuses(reading, query)
	switch {
	case errors.Is(err, tfl.ErrUnavailable):
		return nil, none, errors.New("line status is unavailable: retry in a minute")
	case err != nil:
		return nil, none, errors.New("line status could not be read: check each line id, for example victoria, elizabeth, windrush or 133")
	}

	out := statusOutput{Lines: []lineState{}, Notices: []networkNotice{}}
	states, unknown, nationalRail := lineStatesOf(statuses, query, in.OnlyDisrupted)
	out.StatusUnknownLines = unknown
	out.Lines, out.MoreDisrupted, out.GoodOmitted = fit(states)

	notices, err := issues.FetchNotices(reading, t.cfg.Client)
	out.NoticesUnavailable = err != nil
	for _, notice := range notices {
		// Asked about now, a notice matters until it is over, so strikes
		// announced ahead are not missed.
		if query.window() && !notice.Validity.Overlaps(query.start, query.end) || !query.window() && notice.Validity.End.Before(now) {
			continue
		}
		out.Notices = append(out.Notices, networkNotice{
			Headline: notice.Headline, Text: notice.Text, URL: notice.URL,
			From: londonNow(notice.Validity.Start), To: londonNow(notice.Validity.End),
		})
	}

	until := now
	if query.window() {
		until = query.end
	}
	confidence, valid := plan.ConfidenceFor(until, now)
	switch {
	case confidence == plan.ConfidenceBeyond:
		out.Note = "Works are not published this far ahead: a good service here promises nothing. Ask again nearer the time."
	case query.window():
		out.Note = "A good service ahead of time means no works are published; delays on the day are not known yet."
	}
	out.envelope = t.envelopeFor(used, confidence, valid, nationalRail)
	return nil, out, nil
}

func parseStatusQuery(in statusInput, now time.Time) (statusQuery, error) {
	var query, none statusQuery
	if in.From != "" || in.To != "" {
		var err error
		if query.start, err = ref.ParseQueryTime(in.From, now); err != nil {
			return none, fmt.Errorf("from: %w, for example 2026-12-05 or 2026-12-05T09:00", err)
		}
		to := cmp.Or(in.To, query.start.In(ref.London()).Format(time.DateOnly))
		if query.end, err = ref.ParseQueryTime(to, now); err != nil {
			return none, fmt.Errorf("to: %w, for example 2026-12-06", err)
		}
		// A bare date as the end means the whole of that day.
		if _, err := time.Parse(time.DateOnly, to); err == nil {
			query.end = query.end.AddDate(0, 0, 1).Add(-time.Second)
		}
		if !query.end.After(query.start) {
			return none, errors.New("to is not after from: give a later to, or leave it out for the whole from day")
		}
	}
	for _, line := range in.Lines {
		if line = strings.ToLower(strings.TrimSpace(line)); line != "" {
			query.lines = append(query.lines, line)
		}
	}
	for _, mode := range in.Modes {
		ids, fixed := modeLines[mode]
		switch {
		case !fixed && !slices.Contains(otherModes, mode):
			return none, fmt.Errorf("unknown mode %q: use tube, dlr, elizabeth-line, overground, tram, bus, river-bus, cable-car or national-rail", mode)
		case !query.window():
			query.modes = append(query.modes, mode)
		case !fixed:
			return none, fmt.Errorf("mode %s has no works by mode: name the line ids in lines instead", mode)
		default:
			query.lines = append(query.lines, ids...)
		}
	}
	if len(in.Lines) > maxStatusLines {
		return none, fmt.Errorf("too many lines: give at most %d, or use modes", maxStatusLines)
	}
	if len(query.lines) == 0 && len(query.modes) == 0 {
		query.lines = issues.RailLines
	}
	return query, nil
}

func (t *tools) statuses(ctx context.Context, query statusQuery) ([]issues.LineStatus, error) {
	if query.window() {
		return issues.FetchWindow(ctx, t.cfg.Client, query.lines, query.start, query.end)
	}
	named, err := issues.FetchNow(ctx, t.cfg.Client, query.lines)
	if err != nil {
		return nil, err
	}
	whole, err := issues.FetchModeNow(ctx, t.cfg.Client, query.modes)
	return append(named, whole...), err
}

// lineStatesOf turns the backend's entries into one line entry per distinct
// status, worst first. Lines the backend says nothing about, and rail not
// run by the network that reports no problem, are unknown rather than good.
func lineStatesOf(statuses []issues.LineStatus, query statusQuery, onlyDisrupted bool) (states []lineState, unknown []string, nationalRail bool) {
	type found struct {
		healthy, disrupted bool
		mode               string
	}
	lines := map[string]*found{}
	var order []string
	seen := map[string]bool{}
	for _, status := range statuses {
		line := lines[status.Line]
		if line == nil {
			line = &found{mode: status.Mode}
			lines[status.Line] = line
			order = append(order, status.Line)
		}
		healthy := status.Severity == 10 || status.Severity == 18
		windows := statusWindows(status.Validity, query)
		// Works wholly outside the window leave the line as it normally is.
		if healthy || query.window() && len(status.Validity) > 0 && len(windows) == 0 {
			line.healthy = true
			continue
		}
		line.disrupted = true
		state := lineState{
			Line:     status.Line,
			Severity: string(issues.MapSeverity(status.Severity)),
			Status:   status.SeverityText,
			Reason:   status.Reason,
			Validity: windows,
		}
		if status.Mode != "bus" {
			state.Affected = sections(status.Routes)
		}
		key := fmt.Sprint(state.Line, state.Status, state.Reason, state.Validity)
		if !seen[key] {
			seen[key] = true
			states = append(states, state)
		}
	}
	for _, id := range order {
		line := lines[id]
		nationalRail = nationalRail || line.mode == "national-rail"
		if line.disrupted || !line.healthy {
			continue
		}
		switch {
		case line.mode == "national-rail" || line.mode == "cable-car":
			unknown = append(unknown, id)
		case !onlyDisrupted:
			states = append(states, lineState{Line: id, Status: "Good Service"})
		}
	}
	for _, id := range query.lines {
		if lines[id] == nil && !slices.Contains(unknown, id) {
			unknown = append(unknown, id)
		}
	}
	slices.SortStableFunc(states, func(a, b lineState) int {
		return cmp.Or(cmp.Compare(severityRank(a.Severity), severityRank(b.Severity)), strings.Compare(a.Line, b.Line))
	})
	slices.Sort(unknown)
	return states, unknown, nationalRail
}

// severityRank orders our severities worst first, a good service last.
func severityRank(severity string) int {
	order := []issues.Severity{issues.SeverityBlocking, issues.SeverityMajor, issues.SeverityMinor, issues.SeverityInfo}
	if at := slices.Index(order, issues.Severity(severity)); at >= 0 {
		return at
	}
	return len(order)
}

// statusWindows are the validity periods that matter to the query, in
// London time.
func statusWindows(validity []ref.Span, query statusQuery) []statusWindow {
	var out []statusWindow
	for _, span := range validity {
		if query.window() && !span.Overlaps(query.start, query.end) {
			continue
		}
		out = append(out, statusWindow{From: londonNow(span.Start), To: londonNow(span.End)})
	}
	return out
}

// sections names each affected stretch once, whichever way it is listed.
func sections(routes []issues.AffectedRoute) []string {
	var out []string
	seen := map[[2]string]bool{}
	for _, route := range routes {
		from, to := plan.ShortStop(route.From), plan.ShortStop(route.To)
		if from == "" || to == "" || seen[[2]string{from, to}] || seen[[2]string{to, from}] {
			continue
		}
		seen[[2]string{from, to}] = true
		out = append(out, from+" to "+to)
	}
	if len(out) > maxSections {
		out = append(out[:maxSections], fmt.Sprintf("and %d more sections", len(out)-maxSections))
	}
	return out
}

// fit keeps the answer within its budget: reasons are cut first, then the
// least severe entries are only named or counted.
func fit(states []lineState) (listed []lineState, moreDisrupted []string, goodOmitted int) {
	size := func(state lineState) int {
		raw, err := json.Marshal(state)
		if err != nil {
			return linesBudget
		}
		return len(raw)
	}
	total := 0
	for _, state := range states {
		total += size(state)
	}
	listed = []lineState{}
	used := 0
	for _, state := range states {
		if total > linesBudget {
			state.Reason = cut(state.Reason, longReason)
		}
		if used += size(state); used <= linesBudget {
			listed = append(listed, state)
			continue
		}
		switch {
		case state.Severity == "":
			goodOmitted++
		case !slices.Contains(moreDisrupted, state.Line) &&
			!slices.ContainsFunc(listed, func(shown lineState) bool { return shown.Line == state.Line }):
			moreDisrupted = append(moreDisrupted, state.Line)
		}
	}
	return listed, moreDisrupted, goodOmitted
}

// cut shortens text to at most n runes at a word end, marking that it did.
func cut(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	short := string(runes[:n])
	if words, _, found := strings.CutLast(short, " "); found && words != "" {
		short = words
	}
	// The mark stands apart, so it never reads as part of the last word.
	return strings.TrimSpace(short) + " …"
}
