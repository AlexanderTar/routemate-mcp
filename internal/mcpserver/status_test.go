package mcpserver

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	nowStatus     = "line_status_rail.json"
	weekendStatus = "line_status_range_weekend_detail.trimmed.json"
)

// lineStates reads "line status severity" per listed entry, in order.
func lineStates(got map[string]any) []string {
	var out []string
	for _, line := range objects(got["lines"]) {
		severity, _ := line["severity"].(string)
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %s", line["line"], line["status"], severity)))
	}
	return out
}

func texts(value any) []string {
	var out []string
	list, _ := value.([]any)
	for _, item := range list {
		out = append(out, fmt.Sprint(item))
	}
	return out
}

func TestGetLineStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		args   map[string]any
		// want lists entries that must appear in this order; exact says no
		// others may.
		want       []string
		exact      bool
		unknown    []string
		asked      []string
		confidence string
	}{
		{
			name: "named lines now, worst first", status: nowStatus,
			args:  map[string]any{"lines": []string{"victoria", "Northern", "piccadilly"}},
			want:  []string{"piccadilly Part Suspended major", "northern Minor Delays minor", "victoria Good Service"},
			exact: true, confidence: "live",
		},
		{
			name: "only disrupted", status: nowStatus,
			args:  map[string]any{"lines": []string{"victoria", "northern", "piccadilly"}, "only_disrupted": true},
			want:  []string{"piccadilly Part Suspended major", "northern Minor Delays minor"},
			exact: true, confidence: "live",
		},
		{
			name: "every rail line by default", status: nowStatus,
			args:  map[string]any{},
			want:  []string{"piccadilly Part Suspended major", "victoria Good Service"},
			asked: []string{"windrush", "waterloo-city", "bakerloo"}, confidence: "live",
		},
		{
			name: "weekend window", status: weekendStatus,
			args:       map[string]any{"from": "2026-12-05", "to": "2026-12-06", "lines": []string{"bakerloo", "victoria"}},
			want:       []string{"bakerloo Part Closure major", "victoria Good Service"},
			exact:      true,
			asked:      []string{"/Status/2026-12-05T00:00:00/to/2026-12-06T23:59:59"},
			confidence: "planned",
		},
		{
			name: "works over before the window", status: weekendStatus,
			args:  map[string]any{"from": "2026-12-06T10:00", "to": "2026-12-06T12:00", "lines": []string{"elizabeth"}},
			want:  []string{"elizabeth Good Service"},
			exact: true, confidence: "planned",
		},
		{
			name: "one day", status: weekendStatus,
			args:  map[string]any{"from": "2026-12-06", "lines": []string{"elizabeth"}},
			want:  []string{"elizabeth Part Closure major"},
			asked: []string{"/Status/2026-12-06T00:00:00/to/2026-12-06T23:59:59"}, confidence: "planned",
		},
		{
			name: "a mode over a window", status: weekendStatus,
			args:  map[string]any{"from": "2026-12-06", "modes": []string{"overground"}, "only_disrupted": true},
			want:  []string{"windrush Part Closure major"},
			asked: []string{"liberty,lioness,mildmay,suffragette,weaver,windrush"}, confidence: "planned",
		},
		{
			name: "past the published works", status: weekendStatus,
			args: map[string]any{"from": "2027-06-01", "lines": []string{"victoria"}},
			want: []string{"victoria Good Service"}, confidence: "beyond_published_works",
		},
		{
			name: "a mode now",
			args: map[string]any{"modes": []string{"tube"}, "only_disrupted": true},
			want: []string{"piccadilly Part Suspended major", "central Minor Delays minor"}, confidence: "live",
		},
		{
			name:    "rail without a reported status is unknown, not good",
			args:    map[string]any{"modes": []string{"national-rail"}, "only_disrupted": true},
			want:    []string{"c2c Special Service major"},
			unknown: []string{"gatwick-express", "southern"}, confidence: "live",
		},
		{
			name: "a line the backend says nothing about", status: nowStatus,
			args:    map[string]any{"lines": []string{"victoria", "700"}},
			want:    []string{"victoria Good Service"},
			exact:   true,
			unknown: []string{"700"}, confidence: "live",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newBackend(t)
			if tc.status != "" {
				backend.status = tc.status
			}
			got := answered(t, connect(t, testServer(t, backend)), "get_line_status", tc.args)
			states := lineStates(got)
			if tc.exact && !slices.Equal(states, tc.want) {
				t.Errorf("lines = %v, want %v", states, tc.want)
			}
			from := 0
			for _, want := range tc.want {
				at := slices.Index(states[from:], want)
				if at < 0 {
					t.Fatalf("lines = %v, want %q after position %d", states, want, from)
				}
				from += at + 1
			}
			unknown := texts(got["status_unknown_lines"])
			if len(tc.unknown) == 0 && len(unknown) > 0 {
				t.Errorf("unknown lines = %v, want none", unknown)
			}
			for _, want := range tc.unknown {
				if !slices.Contains(unknown, want) {
					t.Errorf("unknown lines = %v, want %s among them", unknown, want)
				}
			}
			for _, want := range tc.asked {
				if !backend.saw(want) {
					t.Errorf("backend was not asked for %q: %v", want, backend.seen)
				}
			}
			if got["confidence"] != tc.confidence {
				t.Errorf("confidence = %v, want %s", got["confidence"], tc.confidence)
			}
			// Ahead of time "good" only means nothing is published.
			if note, _ := got["note"].(string); (note != "") != (tc.args["from"] != nil) {
				t.Errorf("note = %q for %v", note, tc.args)
			}
		})
	}
}

// A disrupted entry says why, when and where.
func TestGetLineStatusDescribesTheWorks(t *testing.T) {
	backend := newBackend(t)
	backend.status = weekendStatus
	got := answered(t, connect(t, testServer(t, backend)), "get_line_status",
		map[string]any{"from": "2026-12-06", "lines": []string{"bakerloo"}})
	line := objects(got["lines"])[0]
	if reason, _ := line["reason"].(string); !strings.Contains(reason, "Harrow") {
		t.Errorf("reason = %v", line["reason"])
	}
	validity := objects(line["validity"])
	if len(validity) != 1 || validity[0]["from"] != "2026-12-06T04:30:00+00:00" || validity[0]["to"] != "2026-12-07T01:29:00+00:00" {
		t.Errorf("validity = %v", validity)
	}
	affected := texts(line["affected"])
	if len(affected) != 1 || !strings.Contains(affected[0], "Harrow & Wealdstone") || !strings.Contains(affected[0], "Queen's Park") {
		t.Errorf("affected = %v, want the one section between Harrow & Wealdstone and Queen's Park", affected)
	}
}

// Network-wide notices appear while they matter to the time asked about.
func TestGetLineStatusNetworkNotices(t *testing.T) {
	beforeStrike := time.Date(2026, time.November, 24, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		now  time.Time
		args map[string]any
		down []string
		want int
		// unavailable says the notices could not be read.
		unavailable bool
	}{
		{name: "announced ahead", now: beforeStrike, args: map[string]any{}, want: 1},
		{name: "over", now: testNow, args: map[string]any{}, want: 0},
		{name: "window on the day", now: beforeStrike, args: map[string]any{"from": "2026-11-26"}, want: 1},
		{name: "window before it", now: beforeStrike, args: map[string]any{"from": "2026-11-25"}, want: 0},
		{name: "feed down", now: beforeStrike, args: map[string]any{}, down: []string{"yellowbanner"}, want: 0, unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newBackend(t)
			backend.status = nowStatus
			backend.fail = tc.down
			got := answered(t, connect(t, testServerAt(t, backend, tc.now)), "get_line_status", tc.args)
			notices := objects(got["notices"])
			if len(notices) != tc.want {
				t.Fatalf("notices = %v, want %d", notices, tc.want)
			}
			for _, notice := range notices {
				if notice["headline"] == "" || notice["from"] == "" || notice["to"] == "" {
					t.Errorf("notice %v lacks its text or window", notice)
				}
			}
			if unavailable, _ := got["notices_unavailable"].(bool); unavailable != tc.unavailable {
				t.Errorf("notices_unavailable = %v, want %v", unavailable, tc.unavailable)
			}
		})
	}
}

// Hundreds of disrupted lines still fit one answer: the rest are named.
func TestGetLineStatusNamesWhatDoesNotFit(t *testing.T) {
	var lines []string
	for i := range 120 {
		lines = append(lines, fmt.Sprintf(`{"id":"%d","modeName":"bus","lineStatuses":[{"statusSeverity":0,"statusSeverityDescription":"Special Service","reason":"Route %d is on diversion %s","validityPeriods":[{"fromDate":"2026-12-03T08:00:00Z","toDate":"2026-12-04T08:00:00Z"}]}]}`, i+1, i+1, strings.Repeat("along a long list of roads ", 20)))
	}
	backend := newBackend(t)
	backend.statusBody = "[" + strings.Join(lines, ",") + "]"
	session := connect(t, testServer(t, backend))
	got := call(t, session, "get_line_status", map[string]any{"modes": []string{"bus"}})
	if got.isError {
		t.Fatal(got.text)
	}
	if tokens := len(got.text) / 4; tokens > tokenBudget {
		t.Errorf("answer is ~%d tokens, want at most %d", tokens, tokenBudget)
	}
	listed, rest := len(objects(got.structured["lines"])), len(texts(got.structured["more_disrupted_lines"]))
	if listed == 0 || rest == 0 || listed+rest != 120 {
		t.Errorf("%d listed and %d more, want all 120 split between them", listed, rest)
	}
}

// Lines that run well and do not fit are counted rather than dropped.
func TestGetLineStatusCountsGoodLinesThatDoNotFit(t *testing.T) {
	var lines []string
	for i := range 700 {
		lines = append(lines, fmt.Sprintf(`{"id":"%d","modeName":"bus","lineStatuses":[{"statusSeverity":10,"statusSeverityDescription":"Good Service"}]}`, i+1))
	}
	backend := newBackend(t)
	backend.statusBody = "[" + strings.Join(lines, ",") + "]"
	got := call(t, connect(t, testServer(t, backend)), "get_line_status", map[string]any{"modes": []string{"bus"}})
	if got.isError {
		t.Fatal(got.text)
	}
	if tokens := len(got.text) / 4; tokens > tokenBudget {
		t.Errorf("answer is ~%d tokens, want at most %d", tokens, tokenBudget)
	}
	omitted, _ := got.structured["good_lines_omitted"].(float64)
	if listed := len(objects(got.structured["lines"])); omitted == 0 || listed+int(omitted) != 700 {
		t.Errorf("%d listed and %v omitted, want all 700 accounted for", listed, omitted)
	}
}

// Every refusal says how to fix the call.
func TestGetLineStatusErrorsSayHowToFix(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		fail []string
		want []string
	}{
		{name: "unknown mode", args: map[string]any{"modes": []string{"metro"}}, want: []string{"metro", "tube", "bus"}},
		{name: "unknown line", args: map[string]any{"lines": []string{"nosuchline"}}, want: []string{"line id", "victoria"}},
		{name: "bad date", args: map[string]any{"from": "saturday"}, want: []string{"from", "2026-"}},
		{name: "ends before it starts", args: map[string]any{"from": "2026-12-06", "to": "2026-12-05"}, want: []string{"to", "from"}},
		{name: "every bus over a window", args: map[string]any{"from": "2026-12-06", "modes": []string{"bus"}}, want: []string{"bus", "lines"}},
		{name: "backend down", args: map[string]any{}, fail: []string{"/Status"}, want: []string{"unavailable", "retry"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newBackend(t)
			backend.fail = tc.fail
			got := call(t, connect(t, testServer(t, backend)), "get_line_status", tc.args)
			if !got.isError {
				t.Fatalf("answered %s, want an error", got.text)
			}
			for _, want := range tc.want {
				if !strings.Contains(got.text, want) {
					t.Errorf("error %q does not mention %q", got.text, want)
				}
			}
		})
	}
}
