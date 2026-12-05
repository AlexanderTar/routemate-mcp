package mcpserver

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// promptArguments lists each prompt's arguments; a trailing * marks the
// required ones.
func promptArguments(t *testing.T, session *mcp.ClientSession) map[string][]string {
	t.Helper()
	listed, err := session.ListPrompts(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListPrompts: %v", err)
	}
	out := map[string][]string{}
	for _, prompt := range listed.Prompts {
		if prompt.Title == "" || prompt.Description == "" {
			t.Errorf("%s has no title or description", prompt.Name)
		}
		out[prompt.Name] = []string{}
		for _, argument := range prompt.Arguments {
			name := argument.Name
			if argument.Description == "" {
				t.Errorf("%s argument %s has no description", prompt.Name, name)
			}
			if argument.Required {
				name += "*"
			}
			out[prompt.Name] = append(out[prompt.Name], name)
		}
	}
	return out
}

func TestListsPrompts(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	want := map[string][]string{
		"plan_trip":       {"from*", "to*", "arrive_by", "depart_at", "step_free"},
		"next_departures": {"station*", "towards"},
		"line_status":     {"line"},
		"station_access":  {"station*"},
		"recheck_route":   {"route_token"},
	}
	if got := promptArguments(t, session); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("prompts = %v, want %v", got, want)
	}
	// The list is static, like the tools.
	caps := session.InitializeResult().Capabilities
	if caps.Prompts == nil || caps.Prompts.ListChanged {
		t.Errorf("prompts capability = %+v, want it advertised without listChanged", caps.Prompts)
	}
}

// A prompt is one user message holding what was typed and naming the tools
// that answer it.
func TestGetPromptFillsTheArguments(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	for _, tc := range []struct {
		name, prompt string
		args         map[string]string
		want, never  []string
	}{
		{
			name: "arrive by, step free", prompt: "plan_trip",
			args:  map[string]string{"from": "Paddington", "to": "Royal Festival Hall", "arrive_by": "18:45 on Thursday", "step_free": "yes"},
			want:  []string{"plan_journey", "from Paddington to Royal Festival Hall", "arriving by 18:45 on Thursday", "step-free"},
			never: []string{"leaving at"},
		},
		{
			name: "leave at, no preference", prompt: "plan_trip",
			args:  map[string]string{"from": "Brixton", "to": "Greenwich", "depart_at": "09:00", "step_free": "no", "arrive_by": " "},
			want:  []string{"leaving at 09:00"},
			never: []string{"arriving by", "step-free"},
		},
		{
			name: "departures", prompt: "next_departures",
			args: map[string]string{"station": "Oxford Circus", "towards": "Brixton"},
			want: []string{"find_places", "get_departures", "Oxford Circus", "towards Brixton"},
		},
		{
			name: "one line", prompt: "line_status",
			args: map[string]string{"line": "Elizabeth"},
			want: []string{"get_line_status", "Elizabeth"},
		},
		{name: "all lines", prompt: "line_status", want: []string{"get_line_status", "all"}},
		{
			name: "station access", prompt: "station_access",
			args: map[string]string{"station": "Westminster"},
			want: []string{"find_places", "get_station_access", "Westminster"},
		},
		{
			name: "recheck by token", prompt: "recheck_route",
			args: map[string]string{"route_token": "v3.abc.def"},
			want: []string{"check_route", "v3.abc.def"},
		},
		{name: "recheck the last plan", prompt: "recheck_route", want: []string{"check_route"}, never: []string{"route_token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: tc.prompt, Arguments: tc.args})
			if err != nil {
				t.Fatalf("GetPrompt: %v", err)
			}
			if len(got.Messages) != 1 || got.Messages[0].Role != "user" {
				t.Fatalf("messages = %+v, want one from the user", got.Messages)
			}
			text := got.Messages[0].Content.(*mcp.TextContent).Text
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("message %q does not hold %q", text, want)
				}
			}
			for _, never := range tc.never {
				if strings.Contains(text, never) {
					t.Errorf("message %q holds %q", text, never)
				}
			}
		})
	}
}

func TestGetPromptRefusesBadArguments(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	for _, tc := range []struct {
		prompt string
		args   map[string]string
		want   string
	}{
		{prompt: "plan_trip", args: map[string]string{"from": "Brixton"}, want: "to"},
		{prompt: "next_departures", args: map[string]string{"station": "  "}, want: "station"},
		{prompt: "plan_trip", args: map[string]string{"from": "Brixton", "to": "Greenwich", "step_free": "maybe"}, want: "yes or no"},
	} {
		if _, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: tc.prompt, Arguments: tc.args}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("GetPrompt(%s, %v) error = %v, want it to mention %q", tc.prompt, tc.args, err, tc.want)
		}
	}
}

// Wiring guard: the README's example prompts section names exactly the
// prompts the server registers, so neither copy drifts from the other.
func TestReadmeNamesTheRegisteredPrompts(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(readme), "\n## Example prompts\n")
	if !found {
		t.Fatal(`README has no "Example prompts" section`)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	var named []string
	for _, m := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(section, -1) {
		named = append(named, m[1])
	}
	slices.Sort(named)
	named = slices.Compact(named)
	registered := slices.Sorted(maps.Keys(promptArguments(t, connect(t, testServer(t, newBackend(t))))))
	if !slices.Equal(named, registered) {
		t.Errorf("README names prompts %v, the server registers %v", named, registered)
	}
}
