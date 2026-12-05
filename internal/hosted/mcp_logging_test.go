package hosted

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/logging"
	"github.com/AlexanderTar/routemate-mcp/internal/mcpserver"
)

// mcpLogServer is a tiny MCP server with a succeeding and a failing tool,
// so the MCP log line can be exercised without the journey backend.
func mcpLogServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "mcplog", Version: "0"}, nil)
	type journeyInput struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Token string `json:"route_token"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "probe_journey"},
		func(context.Context, *mcp.CallToolRequest, journeyInput) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fine"}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "probe_fail"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return nil, nil, errors.New("boom")
		})
	return server
}

// syncBuffer is a goroutine-safe log sink: a stream's MCP log line is
// written from the handler goroutine after the client hangs up, while the
// test polls for it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// serveMCPLog serves server the way production does: the MCP handler behind
// the request log, with the MCP log middleware registered.
func serveMCPLog(t *testing.T, logs *syncBuffer, server *mcp.Server, tools []string) *httptest.Server {
	t.Helper()
	logger := logging.New(logs)
	server.AddReceivingMiddleware(MCPRequests(logger, tools))
	ts := httptest.NewServer(LogRequests(logger, mcpserver.Handler(server)))
	t.Cleanup(ts.Close)
	return ts
}

func connectMCPLog(t *testing.T, url string) *mcp.ClientSession {
	t.Helper()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: url, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// mcpLogLines returns the decoded JSON log lines with msg "mcp".
func mcpLogLines(t *testing.T, logs *syncBuffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(strings.TrimSpace(logs.String())) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("log line is not JSON: %v (%q)", err, line)
		}
		if decoded["msg"] == "mcp" {
			lines = append(lines, decoded)
		}
	}
	return lines
}

func findMCPLog(t *testing.T, lines []map[string]any, method, tool string) map[string]any {
	t.Helper()
	for _, line := range lines {
		if line["method"] != method {
			continue
		}
		if tool != "" && line["tool"] != tool {
			continue
		}
		return line
	}
	t.Fatalf("no mcp log line for method %q tool %q in %v", method, tool, lines)
	return nil
}

// A tool call gets one MCP log line naming the method and tool with its
// outcome, and the line never carries argument values: no places,
// coordinates or tokens.
func TestMCPLogLabelsToolCallsWithoutArguments(t *testing.T) {
	var logs syncBuffer
	server := mcpLogServer()
	ts := serveMCPLog(t, &logs, server, []string{"probe_journey", "probe_fail"})
	session := connectMCPLog(t, ts.URL)

	from, to, token := "51.5072,-0.1276", "ZZ-SENTINEL-TO-9XQ", "ZZ-SENTINEL-TOKEN-9XQ"
	if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "probe_journey",
		Arguments: map[string]any{"from": from, "to": to, "route_token": token}}); err != nil {
		t.Fatalf("call: %v", err)
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "probe_fail"})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !result.IsError {
		t.Fatal("probe_fail IsError = false, want true")
	}

	lines := mcpLogLines(t, &logs)
	okLine := findMCPLog(t, lines, "tools/call", "probe_journey")
	if okLine["outcome"] != "ok" {
		t.Errorf("probe_journey outcome = %v, want ok", okLine["outcome"])
	}
	failLine := findMCPLog(t, lines, "tools/call", "probe_fail")
	if failLine["outcome"] != "tool_error" {
		t.Errorf("probe_fail outcome = %v, want tool_error", failLine["outcome"])
	}
	for _, line := range lines {
		if _, has := line["duration_ms"]; !has {
			t.Errorf("mcp line %v has no duration_ms", line)
		}
	}
	for _, sentinel := range []string{from, to, token} {
		if strings.Contains(logs.String(), sentinel) {
			t.Errorf("log carries the argument value %q", sentinel)
		}
	}
}

// A tool name the server never registered is logged as unknown, so an
// attacker-chosen string cannot inject into the log.
func TestMCPLogUnknownToolName(t *testing.T) {
	var logs syncBuffer
	server := mcpLogServer()
	ts := serveMCPLog(t, &logs, server, []string{"probe_journey", "probe_fail"})
	session := connectMCPLog(t, ts.URL)

	evil := "evil-tool\nINJECTED-9XQ"
	_, _ = session.CallTool(t.Context(), &mcp.CallToolParams{Name: evil})
	lines := mcpLogLines(t, &logs)
	line := findMCPLog(t, lines, "tools/call", "unknown")
	if line["outcome"] != "error" {
		t.Errorf("unknown tool outcome = %v, want error", line["outcome"])
	}
	if strings.Contains(logs.String(), "INJECTED-9XQ") {
		t.Error("log carries the attacker-chosen tool name")
	}
}

// A long-lived subscriptions/listen stream gets one honest MCP log line:
// method=subscriptions/listen with the stream's whole lifetime, written only
// when the client hangs up.
func TestMCPLogLabelsListenStreams(t *testing.T) {
	var logs syncBuffer
	server := mcpLogServer()
	ts := serveMCPLog(t, &logs, server, []string{"probe_journey", "probe_fail"})

	const meta = `"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
	body := `{"jsonrpc":"2.0","id":2,"method":"subscriptions/listen","params":{"_meta":{` + meta + `,"notifications":{"toolsListChanged":true}}}`
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "subscriptions/listen")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	buf := make([]byte, 512)
	if _, err := resp.Body.Read(buf); err != nil {
		t.Fatalf("listen read: %v", err)
	}

	hold := 2 * time.Second
	time.Sleep(hold)
	for _, line := range mcpLogLines(t, &logs) {
		if line["method"] == "subscriptions/listen" {
			t.Fatalf("listen logged while the stream is still open: %v", line)
		}
	}
	cancel()
	_ = resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	var line map[string]any
	for {
		for _, candidate := range mcpLogLines(t, &logs) {
			if candidate["method"] == "subscriptions/listen" {
				line = candidate
			}
		}
		if line != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if line == nil {
		t.Fatalf("no mcp line for the listen after hangup:\n%s", logs.String())
	}
	if got, _ := line["duration_ms"].(float64); got < hold.Seconds()*1000 {
		t.Errorf("listen duration_ms = %v, want at least %v", got, hold.Milliseconds())
	}
	if line["outcome"] != "ok" {
		t.Errorf("listen outcome = %v, want ok", line["outcome"])
	}
	if _, has := line["tool"]; has {
		t.Errorf("listen line names a tool: %v", line["tool"])
	}
}
