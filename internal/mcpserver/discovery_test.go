package mcpserver

import (
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Every tool says it only reads, repeats safely and reaches outside, and
// carries its title and an icon.
func TestToolsCarryAnnotationsAndIcons(t *testing.T) {
	for _, tool := range listTools(t, connect(t, testServer(t, newBackend(t)))) {
		hints := tool.Annotations
		if hints == nil || tool.Title == "" || hints.Title != tool.Title {
			t.Errorf("%s: title %q, annotations %+v, want the same title in both", tool.Name, tool.Title, hints)
			continue
		}
		if !hints.ReadOnlyHint || !hints.IdempotentHint ||
			hints.DestructiveHint == nil || *hints.DestructiveHint ||
			hints.OpenWorldHint == nil || !*hints.OpenWorldHint {
			t.Errorf("%s annotations = %+v, want read only, idempotent, not destructive, open world", tool.Name, hints)
		}
		checkIcons(t, tool.Name, tool.Icons)
	}
}

func TestInitializeCarriesIconsAndWebsite(t *testing.T) {
	info := connect(t, testServer(t, newBackend(t))).InitializeResult().ServerInfo
	if info.WebsiteURL != "https://routemate.city" {
		t.Errorf("websiteUrl = %q", info.WebsiteURL)
	}
	checkIcons(t, "server", info.Icons)
}

// checkIcons wants the hosted PNG and SVG, each saying what and how big.
func checkIcons(t *testing.T, of string, icons []mcp.Icon) {
	t.Helper()
	var got []string
	for _, icon := range icons {
		got = append(got, icon.Source+" "+icon.MIMEType+" "+slices.Concat(icon.Sizes, []string{""})[0])
	}
	want := []string{
		"https://routemate.city/static/img/icon-512.png image/png 512x512",
		"https://routemate.city/favicon.svg image/svg+xml any",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s icons = %q, want %q", of, got, want)
	}
}

func TestCompletesPromptArguments(t *testing.T) {
	backend := newBackend(t)
	backend.stationData = true
	session := connect(t, testServer(t, backend))
	if session.InitializeResult().Capabilities.Completions == nil {
		t.Fatal("completions capability is not declared")
	}
	complete := func(t *testing.T, prompt, argument, value string) mcp.CompletionResultDetails {
		t.Helper()
		got, err := session.Complete(t.Context(), &mcp.CompleteParams{
			Ref:      &mcp.CompleteReference{Type: "ref/prompt", Name: prompt},
			Argument: mcp.CompleteParamsArgument{Name: argument, Value: value},
		})
		if err != nil {
			t.Fatalf("Complete(%s %s %q): %v", prompt, argument, value, err)
		}
		return got.Completion
	}
	for _, tc := range []struct {
		prompt, argument, value string
		want                    []string
	}{
		// Names starting with the text, then words starting with it, then
		// the rest.
		{"next_departures", "station", "king", []string{
			"King George V", "King Henry's Drive", "King's Cross St Pancras", "Kingsbury",
			"Dalston Kingsland", "Seven Kings",
			"Barking", "Barking Riverside", "Barkingside",
		}},
		{"plan_trip", "from", "Kings Cross St. P", []string{"King's Cross St Pancras"}},
		{"plan_trip", "to", "wharf", []string{"Canary Wharf", "Imperial Wharf"}},
		{"station_access", "station", " oxford c", []string{"Oxford Circus"}},
		{"next_departures", "towards", "paddi", []string{"Paddington"}},
		{"line_status", "line", "Eliz", []string{"elizabeth"}},
		{"line_status", "line", "city", []string{"hammersmith-city", "waterloo-city"}},
		{"plan_trip", "step_free", "y", []string{"yes"}},
		{"next_departures", "station", "zzzz", nil},
		{"line_status", "line", "zzzz", nil},
		{"recheck_route", "route_token", "v3", nil},
		{"no_such_prompt", "station", "king", nil},
	} {
		if got := complete(t, tc.prompt, tc.argument, tc.value); !slices.Equal(got.Values, tc.want) {
			t.Errorf("Complete(%s %s %q) = %q, want %q", tc.prompt, tc.argument, tc.value, got.Values, tc.want)
		}
	}
	// A broad prefix is cut to ten, and says how many there are.
	if got := complete(t, "next_departures", "station", "a"); len(got.Values) != 10 || !got.HasMore || got.Total <= 10 {
		t.Errorf("broad prefix = %d values, hasMore %v, total %d", len(got.Values), got.HasMore, got.Total)
	}
	// Typing never reaches the planner or the place search.
	if backend.saw("/Journey/") || backend.saw("/StopPoint/") {
		t.Error("completion looked places up upstream")
	}
}

func TestCompletionWithoutStationDataOffersNothing(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	got, err := session.Complete(t.Context(), &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/prompt", Name: "next_departures"},
		Argument: mcp.CompleteParamsArgument{Name: "station", Value: "king"},
	})
	if err != nil || len(got.Completion.Values) != 0 {
		t.Errorf("Complete = %v, %v, want no values and no error", got, err)
	}
}
