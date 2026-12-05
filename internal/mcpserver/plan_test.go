package mcpserver

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/plan"
)

// trip is a valid plan_journey call over the default recording.
func trip(extra map[string]any) map[string]any {
	args := map[string]any{"from": "940GZZLUKSX", "to": "940GZZLUCYF", "depart_at": "2026-12-03T11:19"}
	for key, value := range extra {
		args[key] = value
	}
	return args
}

func TestPlanJourney(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	got := answered(t, session, "plan_journey", trip(nil))

	options := objects(got["options"])
	if len(options) == 0 {
		t.Fatalf("no options: %v", got)
	}
	for _, option := range options {
		if token, _ := option["route_token"].(string); token == "" {
			t.Errorf("option %v has no route_token", option["id"])
		}
	}
	if got["confidence"] != "live" {
		t.Errorf("confidence = %v, want live for a trip leaving now", got["confidence"])
	}
	if hint, _ := got["hint"].(string); hint != "" {
		t.Errorf("live answer has hint %q, want none", hint)
	}
	var roles []string
	for _, place := range objects(got["assumed_places"]) {
		roles = append(roles, place["role"].(string))
		if place["name"] == "" || place["lat"] == nil {
			t.Errorf("resolved place %v lacks a name or coordinates", place)
		}
	}
	if !slices.Equal(roles, []string{"from", "to"}) {
		t.Errorf("assumed_places roles = %v, want from and to", roles)
	}
	applied, _ := got["applied"].(map[string]any)
	if depart, _ := applied["depart_at"].(string); !strings.HasPrefix(depart, "2026-12-03T11:19") {
		t.Errorf("applied depart_at = %v, want the requested London time", applied["depart_at"])
	}
}

// lookupBarrier holds each place lookup the journey planner answers until
// want of them are waiting at once, giving up after a while, so lookups made
// one after another are counted as alone.
type lookupBarrier struct {
	*fakeBackend
	want int
	all  chan struct{}

	barrier sync.Mutex
	waiting int
	alone   int
}

func (b *lookupBarrier) RoundTrip(req *http.Request) (*http.Response, error) {
	// A place lookup is a journey from the input to a fixed station.
	if strings.HasSuffix(req.URL.Path, "/to/940GZZLUKSX") {
		b.barrier.Lock()
		if b.waiting++; b.waiting == b.want {
			close(b.all)
		}
		b.barrier.Unlock()
		select {
		case <-b.all:
		case <-time.After(2 * time.Second):
			b.barrier.Lock()
			b.alone++
			b.barrier.Unlock()
		}
	}
	return b.fakeBackend.RoundTrip(req)
}

// Places that need the journey planner to find them are looked up together.
func TestPlanJourneyLooksPlacesUpTogether(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    map[string]any
		lookups int
	}{
		{name: "two postcodes", args: map[string]any{"from": "SE1 9SG", "to": "W1B 5AN"}, lookups: 2},
		{name: "with a via", args: map[string]any{"from": "SE1 9SG", "to": "W1B 5AN", "via": "E8 3DL"}, lookups: 3},
		{name: "address and its postcode", args: map[string]any{"from": "20 Air Street, London W1B 5AN", "to": "940GZZLUCYF"}, lookups: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &lookupBarrier{fakeBackend: newBackend(t), want: tc.lookups, all: make(chan struct{})}
			tc.args["depart_at"] = "2026-12-03T11:19"
			got := answered(t, connect(t, testServer(t, backend)), "plan_journey", tc.args)

			if backend.waiting != tc.lookups || backend.alone != 0 {
				t.Errorf("%d place lookups, %d of them alone; want %d at once", backend.waiting, backend.alone, tc.lookups)
			}
			var roles []string
			for _, place := range objects(got["assumed_places"]) {
				roles = append(roles, place["role"].(string))
			}
			want := []string{"from", "to"}
			if tc.args["via"] != nil {
				want = append(want, "via")
			}
			if !slices.Equal(roles, want) {
				t.Errorf("assumed_places roles = %v, want %v", roles, want)
			}
		})
	}
}

func TestPlanJourneyLaterTripAsksForRecheck(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	got := answered(t, session, "plan_journey", trip(map[string]any{"depart_at": "2026-12-10T09:00"}))
	if got["confidence"] != "planned" {
		t.Errorf("confidence = %v, want planned", got["confidence"])
	}
	if hint, _ := got["hint"].(string); !strings.Contains(hint, "check_route") {
		t.Errorf("hint = %q, want it to name check_route", hint)
	}
}

func TestPlanJourneyCreditsNationalRailOnlyForRailLegs(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		rail    bool
	}{
		{"j_kx_cw.json", false},
		{"j_bx_t5.json", true},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			backend := newBackend(t)
			backend.journey = tc.fixture
			got := answered(t, connect(t, testServer(t, backend)), "plan_journey", trip(nil))
			credit, _ := got["attribution"].(string)
			if !strings.HasPrefix(credit, attribution) {
				t.Errorf("attribution = %q, want the open data credit first", credit)
			}
			if has := strings.HasSuffix(credit, nationalRailCredit); has != tc.rail {
				t.Errorf("National Rail credit present = %v, want %v", has, tc.rail)
			}
		})
	}
}

// A station hub id is not a journey planner input: the planner reads
// "HUBBRX" as the street name Hubbard. The station's numeric code is.
func TestPlanJourneyFromStationHubUsesStationCode(t *testing.T) {
	for _, from := range []string{"HUBBRX", "brixton"} {
		t.Run(from, func(t *testing.T) {
			backend := newBackend(t)
			got := answered(t, connect(t, testServer(t, backend)), "plan_journey", trip(map[string]any{"from": from}))
			paths := backend.journeys()
			if len(paths) != 2 {
				t.Errorf("journey requests = %v, want time and interchange requests from station code 1000031", paths)
			}
			for _, path := range paths {
				if !strings.HasPrefix(path, "1000031/to/940GZZLUCYF?") {
					t.Errorf("journey request %q not from station code 1000031", path)
				}
			}
			places := objects(got["assumed_places"])
			if places[0]["id"] != "HUBBRX" {
				t.Errorf("resolved from = %v, want HUBBRX", places[0])
			}
		})
	}
}

// Without station data, lift faults cannot be matched to stations, so a
// step-free request must not read as yes.
func TestPlanJourneyNamesFeedsItCouldNotRead(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	got := answered(t, session, "plan_journey", trip(map[string]any{
		"preferences": map[string]any{"accessibility": []string{"step_free_to_platform"}},
	}))
	feeds, _ := got["unavailable_feeds"].([]any)
	if !slices.Contains(feeds, any("station_data")) {
		t.Errorf("unavailable_feeds = %v, want station_data", feeds)
	}
	for _, option := range objects(got["options"]) {
		if option["step_free"] == "yes" {
			t.Errorf("option %v is step_free yes without station data", option["id"])
		}
	}
}

func TestPlanJourneyDetailedCarriesEveryLegAndIssue(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	concise := objects(answered(t, session, "plan_journey", trip(nil))["options"])
	detailed := objects(answered(t, session, "plan_journey", trip(map[string]any{"detail": "detailed"}))["options"])
	if len(detailed) != len(concise) {
		t.Fatalf("detailed has %d options, concise %d", len(detailed), len(concise))
	}
	shared := 0
	for i, option := range detailed {
		legs, short := objects(option["legs"]), objects(concise[i]["legs"])
		if len(legs) != len(short) {
			t.Fatalf("option %d: detailed has %d legs, concise %d", i, len(legs), len(short))
		}
		for k, leg := range legs {
			if leg["stops"] == nil {
				t.Errorf("option %d leg %d has no stops", i, k)
			}
			issues, shortIssues := objects(leg["issues"]), objects(short[k]["issues"])
			if len(issues) != len(shortIssues) {
				t.Errorf("option %d leg %d: detailed has %d issues, concise %d", i, k, len(issues), len(shortIssues))
			}
			for n, issue := range issues {
				if text, _ := issue["text"].(string); text == "" || issue["same_as"] != nil {
					t.Errorf("option %d leg %d issue %d = %v, want its full text", i, k, n, issue)
				}
				if n < len(shortIssues) && shortIssues[n]["same_as"] != nil {
					shared++
				}
			}
		}
	}
	if shared == 0 {
		t.Errorf("no concise issue points at another's text: the test compares nothing")
	}
}

// Every refusal says how to fix the call.
func TestPlanJourneyErrorsSayHowToFix(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		fail []string
		want []string
	}{
		{name: "missing to", args: map[string]any{"from": "940GZZLUKSX"}, want: []string{"to"}},
		{name: "unknown place", args: trip(map[string]any{"from": "zzz-no-such-place"}), want: []string{"from", "postcode"}},
		{name: "both unknown", args: map[string]any{"from": "zzz-no-such-place", "to": "zzz-nor-this"}, want: []string{"from: ", "zzz-no-such-place"}},
		{name: "unresolvable via", args: trip(map[string]any{"via": "zzz-no-such-place"}), want: []string{"via", "postcode"}},
		{name: "arrive before depart", args: trip(map[string]any{"arrive_by": "2026-12-03T09:00"}), want: []string{"arrive_by", "depart_at"}},
		{name: "bad time", args: trip(map[string]any{"depart_at": "tomorrow"}), want: []string{"ISO 8601"}},
		{name: "unknown optimise", args: trip(map[string]any{"preferences": map[string]any{"optimise": "quickest"}}), want: []string{"fewest_changes"}},
		{name: "unknown mode", args: trip(map[string]any{"preferences": map[string]any{"modes_avoid": []string{"metro"}}}), want: []string{"metro", "tube"}},
		{name: "too many options", args: trip(map[string]any{"max_options": 20}), want: []string{"max_options"}},
		{name: "unknown detail", args: trip(map[string]any{"detail": "full"}), want: []string{"concise", "detailed"}},
		{name: "backend down", args: trip(nil), fail: []string{"/Journey/"}, want: []string{"retry"}},
		{name: "backend down at place lookup", args: trip(map[string]any{"from": "brixton"}), fail: []string{"/"}, want: []string{"from", "unavailable", "retry"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newBackend(t)
			backend.fail = tc.fail
			got := call(t, connect(t, testServer(t, backend)), "plan_journey", tc.args)
			if !got.isError {
				t.Fatalf("answered %s, want an error", got.text)
			}
			for _, want := range tc.want {
				if !strings.Contains(got.text, want) {
					t.Errorf("error %q does not mention %q", got.text, want)
				}
			}
			if strings.Contains(got.text, "/Journey/") {
				t.Errorf("error %q exposes the backend request", got.text)
			}
		})
	}
}

// A default answer too long for an agent's context drops options from the
// end, keeps at least three, and says how to see them all. Detailed
// answers are never cut.
func TestPlanJourneyKeepsDefaultAnswersShort(t *testing.T) {
	backend := newBackend(t)
	backend.journey = "j_kx_cw_multimodal.json"
	// Short route tokens leave more room, so the answer needs more bulk
	// before options are dropped.
	backend.plant = strings.Repeat("long notice ", 100)
	session := connect(t, testServer(t, backend))
	args := trip(map[string]any{"max_options": 6})

	got := answered(t, session, "plan_journey", args)
	options := objects(got["options"])
	if len(options) < 3 || len(options) >= 6 {
		t.Fatalf("answer has %d options, want fewer than 6 and at least 3", len(options))
	}
	if tokens := len(call(t, session, "plan_journey", args).text) / 4; tokens > tokenBudget {
		t.Errorf("answer is ~%d tokens, want at most %d", tokens, tokenBudget)
	}
	if notice, _ := got["notice"].(string); !strings.Contains(notice, "detailed") {
		t.Errorf("notice = %q, want it to say how to see every option", notice)
	}
	if !slices.ContainsFunc(options, func(option map[string]any) bool {
		labels, _ := option["labels"].([]any)
		return slices.Contains(labels, any("fastest"))
	}) {
		t.Errorf("no shown option is labelled fastest: %v", options)
	}

	args["detail"] = "detailed"
	if all := objects(answered(t, session, "plan_journey", args)["options"]); len(all) != 6 {
		t.Errorf("detailed answer has %d options, want 6", len(all))
	}
}

// When even three options are too long, issue texts are cut short instead:
// no option or issue goes missing, and the answer says where the rest is.
func TestPlanJourneyCutsLongIssueTextsToFit(t *testing.T) {
	for _, maxOptions := range []int{3, 6} {
		backend := newBackend(t)
		backend.journey = "j_kx_cw_multimodal.json"
		backend.plant = strings.Repeat("long notice – ", 300)
		session := connect(t, testServer(t, backend))
		args := trip(map[string]any{"max_options": maxOptions})

		got := call(t, session, "plan_journey", args)
		if tokens := len(got.text) / 4; tokens > tokenBudget {
			t.Errorf("max_options %d: answer is ~%d tokens, want at most %d", maxOptions, tokens, tokenBudget)
		}
		short := objects(answered(t, session, "plan_journey", args)["options"])
		if len(short) != 3 {
			t.Fatalf("max_options %d: answer has %d options, want 3", maxOptions, len(short))
		}
		if notice, _ := got.structured["notice"].(string); !strings.Contains(notice, "shortened") {
			t.Errorf("max_options %d: notice = %q, want it to say texts are shortened", maxOptions, notice)
		}
		args["detail"] = "detailed"
		full := objects(answered(t, session, "plan_journey", args)["options"])
		byID := map[string]map[string]any{}
		for _, option := range full {
			id, _ := option["id"].(string)
			byID[id] = option
		}
		compared := 0
		for _, option := range short {
			id, _ := option["id"].(string)
			match, ok := byID[id]
			if !ok {
				t.Errorf("max_options %d: short option %q missing in detailed", maxOptions, id)
				continue
			}
			if got, want := issueCount(option), issueCount(match); got != want {
				t.Errorf("max_options %d: option %s has %d issues, want all %d", maxOptions, id, got, want)
			} else if want > 0 {
				compared++
			}
		}
		if compared == 0 {
			t.Errorf("max_options %d: no compared option has issues, want one to prove texts shorten", maxOptions)
		}
	}
}

func issueCount(option map[string]any) int {
	total := 0
	for _, leg := range objects(option["legs"]) {
		total += len(objects(leg["issues"]))
	}
	return total
}

// A long multi-leg answer with many issues stays under the token budget:
// options drop first, then notes and the least severe issues.
func TestPlanJourneyEnforcesTokenBudget(t *testing.T) {
	backend := newBackend(t)
	backend.journey = "j_kx_cw_multimodal.json"
	backend.statusBody = manyDisruptions(30)
	session := connect(t, testServer(t, backend))
	got := call(t, session, "plan_journey", trip(map[string]any{"max_options": 6}))
	if got.isError {
		t.Fatalf("plan_journey failed: %s", got.text)
	}
	if tokens := len(got.text) / 4; tokens > tokenBudget {
		t.Errorf("answer is ~%d tokens, want at most %d", tokens, tokenBudget)
	}
}

// manyDisruptions builds a status payload of count long minor delays on
// each of the tube lines the multimodal journey rides, all covering the
// trip.
func manyDisruptions(count int) string {
	lines := []string{"northern", "jubilee"}
	var entries []string
	for i := range count {
		for _, line := range lines {
			reason := "Delays on the " + line + " line for planned engineering works. " +
				strings.Repeat("Please allow extra time for your journey. ", 8) +
				"Work item " + strings.Repeat("0123456789", 3) + "-" + strings.Repeat(string(rune('a'+i%26)), 4) + "."
			entries = append(entries, `{"id":"`+line+`","modeName":"tube","lineStatuses":[{"statusSeverity":7,`+
				`"statusSeverityDescription":"Minor Delays","reason":`+quoted(reason)+`,`+
				`"validityPeriods":[{"fromDate":"2026-12-03T00:00:00Z","toDate":"2026-12-04T00:00:00Z"}]}]}`)
		}
	}
	return "[" + strings.Join(entries, ",") + "]"
}

func quoted(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// The last mile of budget enforcement drops the least severe issues
// first, and never a closure that blocks travel: blocking issues, major
// planned works and bus diversions lifted to major because a skipped stop
// is not served all survive. Dropping issues leaves a notice pointing at
// detail=detailed.
func TestEnforceLastMileKeepsBlockingIssues(t *testing.T) {
	text := strings.Repeat("long disruption text ", 20)
	skippedDiversion := func(stop string) plan.CondensedIssue {
		return plan.CondensedIssue{
			Severity: issues.SeverityMajor, Kind: issues.KindBusDiversion,
			Text: "ROUTE 70 on diversion. STOPS NOT SERVED: " + stop + ". " + text,
			Line: "70", Place: stop,
		}
	}
	overBudget := func(extra ...plan.CondensedIssue) planOutput {
		var found []plan.CondensedIssue
		for range 150 {
			found = append(found, plan.CondensedIssue{Severity: issues.SeverityMinor, Kind: issues.KindLineStatus, Text: text, Line: "northern"})
		}
		for range 150 {
			found = append(found, plan.CondensedIssue{Severity: issues.SeverityMajor, Kind: issues.KindLineStatus, Text: text, Line: "northern"})
		}
		found = append(found, extra...)
		found = append(found, plan.CondensedIssue{Severity: issues.SeverityBlocking, Kind: issues.KindPlannedWork, Text: "Closure: " + text, Line: "northern"})
		found = append(found, plan.CondensedIssue{Severity: issues.SeverityMajor, Kind: issues.KindPlannedWork, Text: "Part closure: " + text, Line: "northern"})
		out := planOutput{}
		out.Options = []plan.CondensedOption{{
			ID: "A", Legs: []plan.CondensedLeg{{Mode: "tube", Line: "northern", Issues: found}},
		}}
		return out
	}
	for _, tc := range []struct {
		name      string
		mode      string
		line      string
		extra     []plan.CondensedIssue
		kept      int
		keptKinds []issues.Kind
	}{
		{
			name: "blocking closure and major part closure survive", mode: "tube", line: "northern",
			kept: 2, keptKinds: []issues.Kind{issues.KindPlannedWork},
		},
		{
			name: "skipped-stop diversions survive with the blocking ones", mode: "bus", line: "70",
			extra: []plan.CondensedIssue{skippedDiversion("Chiswick Business Park"), skippedDiversion("Kew Bridge")},
			kept:  4, keptKinds: []issues.Kind{issues.KindPlannedWork, issues.KindBusDiversion},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := overBudget(tc.extra...)
			for i := range out.Options {
				for j := range out.Options[i].Legs {
					out.Options[i].Legs[j].Mode = tc.mode
					out.Options[i].Legs[j].Line = tc.line
				}
			}
			if fits, _ := fitsAnswer(out); fits {
				t.Fatal("single option with a hundred issues fits, want an over-budget input")
			}
			enforceLastMile(&out)
			if fits, _ := fitsAnswer(out); !fits {
				t.Errorf("enforced answer is ~%d tokens, want at most %d", len(mustMarshal(t, out))/4, tokenBudget)
			}
			kept := 0
			for _, leg := range out.Options[0].Legs {
				kept += len(leg.Issues)
			}
			if kept != tc.kept {
				t.Fatalf("enforced option has %d issues, want %d", kept, tc.kept)
			}
			for _, issue := range out.Options[0].Legs[0].Issues {
				if !slices.Contains(tc.keptKinds, issue.Kind) {
					t.Errorf("kept issue kind = %q, want one of %v", issue.Kind, tc.keptKinds)
				}
			}
			if !strings.Contains(out.Notice, "left out") || !strings.Contains(out.Notice, "detail=detailed") {
				t.Errorf("notice = %q, want it to say issues were left out and detail=detailed shows them", out.Notice)
			}
		})
	}
}

// When blocking closures alone exceed the budget, the answer stays over
// budget rather than dropping what blocks travel.
func TestEnforceLastMileResidualKeepsBlockingOverBudget(t *testing.T) {
	text := strings.Repeat("closure text ", 30)
	var found []plan.CondensedIssue
	for range 200 {
		found = append(found, plan.CondensedIssue{Severity: issues.SeverityBlocking, Kind: issues.KindPlannedWork, Text: text, Line: "northern"})
	}
	out := planOutput{}
	out.Options = []plan.CondensedOption{{
		ID: "A", Legs: []plan.CondensedLeg{{Mode: "tube", Line: "northern", Issues: found}},
	}}
	enforceLastMile(&out)
	if fits, _ := fitsAnswer(out); fits {
		t.Fatal("blocking-only over-budget answer fits, want the residual case")
	}
	for _, leg := range out.Options[0].Legs {
		if len(leg.Issues) == 0 {
			t.Errorf("residual answer dropped its blocking issues")
		}
	}
}

func mustMarshal(t *testing.T, out planOutput) []byte {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

// The default answer never passes the hard ceiling, on any recorded
// journey, quiet or buried in long disruption texts. answerBytes aims for
// about 2,000 tokens; long multi-leg trips may run over that, never this.
func TestPlanJourneyDefaultAnswerStaysUnderTheCeiling(t *testing.T) {
	const ceiling = 2500
	recorded, err := filepath.Glob("../plan/testdata/j_*.json")
	if err != nil || len(recorded) == 0 {
		t.Fatalf("journey recordings: %v (%d found)", err, len(recorded))
	}
	for _, path := range recorded {
		for _, plant := range []string{"", strings.Repeat("long notice – ", 300)} {
			name := filepath.Base(path)
			backend := newBackend(t)
			backend.journey, backend.plant = name, plant
			got := call(t, connect(t, testServer(t, backend)), "plan_journey", trip(nil))
			if got.isError {
				t.Fatalf("%s: %s", name, got.text)
			}
			if tokens := len(got.text) / 4; tokens > ceiling {
				t.Errorf("%s (long texts %v): answer is ~%d tokens, want at most %d", name, plant != "", tokens, ceiling)
			}
		}
	}
}
