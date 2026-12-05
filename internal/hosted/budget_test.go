package hosted

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/mcpserver"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// roundTrip answers upstream requests without a network.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// budgetedClient is an upstream client on a fake backend, spending srv's
// per-user budgets.
func budgetedClient(srv *Server) *tfl.Client {
	backend := roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	// The shared limiter is not under test: keep it out of the way.
	return tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}),
		tfl.WithRateLimit(100_000), tfl.WithGate(srv.SpendUpstream))
}

// upstream makes n uncached upstream calls as caller and returns how many
// were allowed and the first refusal.
func upstream(t *testing.T, client *tfl.Client, caller string, next *int, n int) (allowed int, refused error) {
	t.Helper()
	ctx := tfl.WithCaller(t.Context(), caller)
	for range n {
		*next++
		if _, err := client.Get(ctx, "/Line/"+strconv.Itoa(*next)+"/Status"); err != nil {
			return allowed, err
		}
		allowed++
	}
	return allowed, nil
}

// Each user gets 60 upstream calls a minute and 1,000 a day; the next one is
// refused with how long to wait. Cached answers are free, and one user's
// spending never touches another's.
func TestUpstreamBudgets(t *testing.T) {
	srv, user, _ := newTestServer(t)
	other, err := srv.store.CreateUser(t.Context(), "budgetother@example.com")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	srv.now = func() time.Time { return now }
	client := budgetedClient(srv)
	path := 0

	refusedWith := func(err error, limit int, window time.Duration) {
		t.Helper()
		spent, ok := errors.AsType[*BudgetError](err)
		if !ok || spent.Limit != limit || spent.Window != window {
			t.Fatalf("refusal = %v, want the %d per %v budget", err, limit, window)
		}
		if spent.RetryIn <= 0 || spent.RetryIn > window {
			t.Fatalf("retry in %v, want within %v", spent.RetryIn, window)
		}
		if !strings.Contains(spent.Error(), strconv.Itoa(limit)) {
			t.Fatalf("message %q does not say the limit", spent.Error())
		}
	}

	allowed, err := upstream(t, client, user.ID, &path, 61)
	if allowed != 60 {
		t.Fatalf("allowed in the first minute = %d (%v), want 60", allowed, err)
	}
	refusedWith(err, 60, time.Minute)

	if _, err := client.Get(tfl.WithCaller(t.Context(), user.ID), "/Line/1/Status"); err != nil {
		t.Fatalf("a cached answer was refused: %v", err)
	}
	if got, err := upstream(t, client, other.ID, &path, 1); got != 1 {
		t.Fatalf("another user was refused: %v", err)
	}

	day := 60
	for day < 1000 {
		now = now.Add(time.Minute)
		got, err := upstream(t, client, user.ID, &path, min(60, 1000-day))
		if err != nil {
			t.Fatalf("refused after %d calls today: %v", day+got, err)
		}
		day += got
	}
	now = now.Add(time.Minute)
	allowed, err = upstream(t, client, user.ID, &path, 1)
	if allowed != 0 {
		t.Fatal("call 1,001 of the day was allowed")
	}
	refusedWith(err, 1000, 24*time.Hour)

	now = now.Add(24 * time.Hour)
	if _, err := upstream(t, client, user.ID, &path, 1); err != nil {
		t.Fatalf("refused the next day: %v", err)
	}

	t.Run("a user's own limits override the defaults", func(t *testing.T) {
		if err := srv.store.SetBudget(t.Context(), Budget{UserID: other.ID, MinuteLimit: 2, DayLimit: 5}); err != nil {
			t.Fatalf("set budget: %v", err)
		}
		now = now.Add(time.Minute)
		allowed, err := upstream(t, client, other.ID, &path, 3)
		if allowed != 2 {
			t.Fatalf("allowed = %d (%v), want 2", allowed, err)
		}
		refusedWith(err, 2, time.Minute)
	})
}

// bearer adds a personal API key to every request.
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// hostedSession connects an MCP client over HTTP with an API key to server
// behind the hosted guard.
func hostedSession(t *testing.T, srv *Server, server *mcp.Server, key string) *mcp.ClientSession {
	t.Helper()
	endpoint := httptest.NewServer(srv.RequireAuth(mcpserver.Handler(server)))
	t.Cleanup(endpoint.Close)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: endpoint.URL, HTTPClient: &http.Client{Transport: bearer(key)}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// probeServer has one tool that makes two upstream calls and, like the real
// tools' enrichment, carries on when one fails.
func probeServer(client *tfl.Client) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "probe", Version: "0"}, nil)
	type input struct {
		Line string `json:"line"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "probe"}, func(ctx context.Context, _ *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
		for _, path := range []string{"/Line/" + in.Line + "/Status", "/Line/" + in.Line + "/Disruption"} {
			_, _ = client.Get(ctx, path)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "all clear"}}}, nil, nil
	})
	return server
}

func probe(t *testing.T, session *mcp.ClientSession, line string) (text string, isError bool) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "probe", Arguments: map[string]any{"line": line}})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	for _, content := range result.Content {
		if c, ok := content.(*mcp.TextContent); ok {
			text += c.Text
		}
	}
	return text, result.IsError
}

// A tool call that runs out of budget answers with the instructive error,
// never with an answer built on half the data; other gates run before the
// tool does.
func TestToolCallsSpendTheCallersBudget(t *testing.T) {
	srv, user, _ := newTestServer(t)
	if err := srv.store.SetBudget(t.Context(), Budget{UserID: user.ID, MinuteLimit: 3, DayLimit: 100}); err != nil {
		t.Fatalf("set budget: %v", err)
	}
	key, err := srv.CreateKey(t.Context(), user.ID, "agent")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	client := budgetedClient(srv)

	var blocked error
	server := probeServer(client)
	server.AddReceivingMiddleware(srv.ToolCalls(func(_ context.Context, userID string) error {
		if userID != user.ID {
			t.Errorf("gate saw user %q, want %q", userID, user.ID)
		}
		return blocked
	}))
	session := hostedSession(t, srv, server, key)

	if text, isError := probe(t, session, "victoria"); isError {
		t.Fatalf("within budget: %s", text)
	}
	text, isError := probe(t, session, "central")
	if !isError || strings.Contains(text, "all clear") || !strings.Contains(text, "3") {
		t.Fatalf("over budget = error %v %q, want the budget error", isError, text)
	}
	if got := client.CallerCounts()[user.ID]; got != 3 {
		t.Fatalf("upstream calls counted to the user = %d, want 3", got)
	}

	blocked = errors.New("no plan: visit the account page")
	text, isError = probe(t, session, "district")
	if !isError || !strings.Contains(text, blocked.Error()) {
		t.Fatalf("gated call = error %v %q, want the gate's error", isError, text)
	}
	if got := client.CallerCounts()[user.ID]; got != 3 {
		t.Fatalf("a gated call still reached upstream: %d calls", got)
	}
	if _, err := session.ListTools(t.Context(), nil); err != nil {
		t.Fatalf("tools/list is gated: %v", err)
	}
}
