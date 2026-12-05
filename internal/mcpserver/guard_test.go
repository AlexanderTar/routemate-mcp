package mcpserver

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// tokenBudget caps one answer in estimated tokens (bytes/4).
const tokenBudget = 2000

// guardKey is the backend key the guarded server runs with; marker travels
// with an echoed key through the backend's text, to prove that text really
// reaches the answers being scanned.
const (
	guardKey = "guard-planted-key-0123456789"
	marker   = "echo-marker"
)

// example is one valid call of a tool, on the largest recordings.
type example struct {
	name string
	now  time.Time
	// set changes the fake backend before the server starts.
	set func(*fakeBackend)
	// args may make earlier calls, for inputs only the server can give.
	args func(*testing.T, *mcp.ClientSession) map[string]any
	// marked says the backend's status text must show in the answer.
	marked bool
}

func fixed(args map[string]any) func(*testing.T, *mcp.ClientSession) map[string]any {
	return func(*testing.T, *mcp.ClientSession) map[string]any { return args }
}

// exampleCalls holds at least one valid call for every tool the server
// lists: a new tool has to be added here before the suite passes.
var exampleCalls = map[string][]example{
	"find_places": {
		{name: "most matches", args: fixed(map[string]any{"query": "brixton", "limit": 10})},
		{name: "docks near a point", args: fixed(map[string]any{"query": "51.5308,-0.1219", "types": []string{"bike_dock"}, "limit": 10})},
	},
	"get_departures": {
		{name: "longest board", now: boardNow, args: fixed(map[string]any{"stop": "940GZZLUKSX", "limit": 20})},
	},
	"get_line_status": {
		{name: "every rail line", set: func(f *fakeBackend) { f.status = "line_status_rail.json" }, args: fixed(map[string]any{}), marked: true},
		{name: "every bus diversion", args: fixed(map[string]any{"modes": []string{"bus"}})},
		{
			name: "weekend of closures",
			set:  func(f *fakeBackend) { f.status = "line_status_range_weekend_detail.trimmed.json" },
			args: fixed(map[string]any{"from": "2026-12-05", "to": "2026-12-06"}), marked: true,
		},
	},
	"get_station_access": {
		{
			name: "a large interchange",
			set:  func(f *fakeBackend) { f.stationData = true },
			args: fixed(map[string]any{"station": "940GZZLUKSX"}),
		},
		{
			name: "faults and notices", set: func(f *fakeBackend) { f.stationData = true },
			args: fixed(map[string]any{"station": "940GZZLUOAK"}), marked: true,
		},
	},
	"plan_journey": {
		{
			name: "six multi-modal options",
			set:  func(f *fakeBackend) { f.journey = "j_kx_cw_multimodal.json" },
			args: fixed(trip(map[string]any{"max_options": 6})), marked: true,
		},
		{
			name: "long journey with rail",
			set:  func(f *fakeBackend) { f.journey = "j_bx_t5.json" },
			args: fixed(trip(map[string]any{"max_options": 6, "preferences": map[string]any{"accessibility": []string{"step_free_to_train"}}})),
		},
	},
	"check_route": {
		{
			name: "token",
			args: func(t *testing.T, client *mcp.ClientSession) map[string]any {
				planned := answered(t, client, "plan_journey", trip(nil))
				return map[string]any{"route_token": objects(planned["options"])[0]["route_token"]}
			},
		},
		{
			name: "legs through a weekend of closures",
			now:  time.Date(2026, time.December, 6, 10, 0, 0, 0, time.UTC),
			set:  func(f *fakeBackend) { f.status = "line_status_range_weekend_detail.trimmed.json" },
			args: fixed(map[string]any{"legs": []any{
				map[string]any{"mode": "tube", "line": "bakerloo", "start": "2026-12-06T11:30"},
				map[string]any{"mode": "tube", "line": "district"},
				map[string]any{"mode": "elizabeth-line", "line": "elizabeth", "start": "2026-12-06T08:00"},
				map[string]any{"mode": "overground", "line": "windrush", "start": "2026-12-06T12:00"},
				map[string]any{"mode": "overground", "line": "mildmay"},
				map[string]any{"mode": "overground", "line": "lioness"},
			}}), marked: true,
		},
	},
}

// Every answer of every tool, with a backend that echoes keys back, holds
// no key and stays inside the token budget.
func TestEveryToolAnswerIsKeyFreeAndSmall(t *testing.T) {
	listed := listTools(t, connect(t, testServer(t, newBackend(t))))
	guardTools(t, listed, func(t *testing.T, backend *fakeBackend, now time.Time) *mcp.Server {
		client := tfl.New(guardKey, tfl.WithHTTPClient(&http.Client{Transport: backend}))
		return New(Config{Client: client, TokenKey: testTokenKey, Now: func() time.Time { return now }})
	})
}

func guardTools(t *testing.T, listed []*mcp.Tool, build func(*testing.T, *fakeBackend, time.Time) *mcp.Server) {
	t.Helper()
	for _, tool := range listed {
		examples := exampleCalls[tool.Name]
		if len(examples) == 0 {
			t.Errorf("tool %s has no example call: add one to exampleCalls", tool.Name)
			continue
		}
		for _, ex := range examples {
			t.Run(tool.Name+"/"+ex.name, func(t *testing.T) {
				backend := newBackend(t)
				backend.plant = marker + " app_key=" + guardKey + ` {"app_key":"another-key-value"}`
				if ex.set != nil {
					ex.set(backend)
				}
				now := ex.now
				if now.IsZero() {
					now = testNow
				}
				client := connect(t, build(t, backend, now))
				got := call(t, client, tool.Name, ex.args(t, client))
				if got.isError {
					t.Fatalf("example call failed: %s", got.text)
				}
				raw := []byte(got.text)
				if bytes.Contains(raw, []byte(guardKey)) || !bytes.Equal(raw, tfl.ScrubAppKey(raw)) {
					t.Errorf("answer carries a key: %s", got.text)
				}
				if tokens := len(raw) / 4; tokens > tokenBudget {
					t.Errorf("answer is ~%d tokens, want at most %d", tokens, tokenBudget)
				}
				if ex.marked && !strings.Contains(got.text, marker) {
					t.Errorf("the backend's text is not in the answer, so the key scan proves nothing")
				}
				t.Logf("~%d tokens", len(raw)/4)
			})
		}
	}
}
