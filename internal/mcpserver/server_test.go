package mcpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// testNow is inside the recorded journeys' day.
var testNow = time.Date(2026, time.December, 3, 11, 0, 0, 0, time.UTC)

var testTokenKey = []byte("test-key-with-enough-entropy-123456")

// testServer builds the server over a fake backend and a fake clock.
func testServer(t *testing.T, backend http.RoundTripper) *mcp.Server {
	t.Helper()
	return testServerAt(t, backend, testNow)
}

func testServerAt(t *testing.T, backend http.RoundTripper, now time.Time) *mcp.Server {
	t.Helper()
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}))
	return New(Config{
		Client:   client,
		TokenKey: testTokenKey,
		Now:      func() time.Time { return now },
	})
}

// connect joins an in-memory client to server.
func connect(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func listTools(t *testing.T, session *mcp.ClientSession) []*mcp.Tool {
	t.Helper()
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	return listed.Tools
}

func TestListsReadOnlyTools(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	var names []string
	for _, tool := range listTools(t, session) {
		names = append(names, tool.Name)
		hints := tool.Annotations
		if hints == nil || !hints.ReadOnlyHint || hints.OpenWorldHint == nil || !*hints.OpenWorldHint {
			t.Errorf("%s annotations = %+v, want readOnlyHint and openWorldHint", tool.Name, hints)
		}
		if tool.OutputSchema == nil {
			t.Errorf("%s has no output schema", tool.Name)
		}
	}
	slices.Sort(names)
	if want := []string{"check_route", "find_places", "get_departures", "get_line_status", "get_station_access", "plan_journey"}; !slices.Equal(names, want) {
		t.Errorf("tools = %v, want %v", names, want)
	}
}

// The tool list never changes at runtime, so the server must not advertise
// tools listChanged: otherwise clients hold a subscriptions/listen stream
// open for the whole session, and each one logs as a minutes-long /mcp POST.
func TestToolsCapabilityOmitsListChanged(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	caps := session.InitializeResult().Capabilities
	if caps == nil || caps.Tools == nil {
		t.Fatalf("capabilities = %+v, want tools advertised", caps)
	}
	if caps.Tools.ListChanged {
		t.Error("tools listChanged = true, want false (the tool list is static)")
	}
	// Logging stays unadvertised too (deprecated SEP-2577, never used):
	// staticcheck SA1019 fails the build if anyone names it again.
}

// ToolNames must list exactly the registered tools: the hosted MCP log line
// checks names against it, so drift would mislabel real calls as unknown.
func TestToolNamesMatchesRegisteredTools(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	var registered []string
	for _, tool := range listTools(t, session) {
		registered = append(registered, tool.Name)
	}
	slices.Sort(registered)
	got := ToolNames()
	slices.Sort(got)
	if !slices.Equal(got, registered) {
		t.Errorf("ToolNames() = %v, registered tools = %v", got, registered)
	}
}

// Streamable HTTP is stateless: initialize, tools/list and tool calls work
// as separate requests with no session, for both protocol generations
// clients use.
func TestHTTPHandlerAnswersWithoutSession(t *testing.T) {
	server := httptest.NewServer(Handler(testServer(t, stationBackend(t))))
	t.Cleanup(server.Close)
	post := func(body, version string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if version != "" {
			req.Header.Set("Mcp-Protocol-Version", version)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		answer, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("reading answer: %v", err)
		}
		return resp.StatusCode, string(answer)
	}
	for _, version := range []string{"2024-11-05", "2025-06-18"} {
		code, answer := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"`+version+`","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`, "")
		if code != http.StatusOK || !strings.Contains(answer, `"protocolVersion":"`+version+`"`) {
			t.Errorf("initialize %s = %d %s", version, code, answer)
		}
		code, answer = post(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, version)
		if code != http.StatusOK || !strings.Contains(answer, `"plan_journey"`) {
			t.Errorf("tools/list %s = %d %s", version, code, answer)
		}
		for name, args := range map[string]string{
			"find_places":        `{"query":"brixton"}`,
			"plan_journey":       `{"from":"940GZZLUKSX","to":"940GZZLUCYF","depart_at":"2026-12-03T11:19"}`,
			"check_route":        `{"legs":[{"mode":"tube","line":"northern"}]}`,
			"get_departures":     `{"stop":"940GZZLUKSX"}`,
			"get_line_status":    `{"lines":["northern"]}`,
			"get_station_access": `{"station":"940GZZLUOAK"}`,
		} {
			code, answer = post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`, version)
			if code != http.StatusOK || !strings.Contains(answer, `"retrieved_at"`) || strings.Contains(answer, `"isError":true`) {
				t.Errorf("tools/call %s %s = %d %s", name, version, code, answer)
			}
		}
	}
}
