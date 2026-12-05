package hosted

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The test /mcp mount must enforce the upstream budget, the way production
// does: a user with no budget left is refused instead of answered.
func TestBudgetGateAppliesOnTestMount(t *testing.T) {
	srv, user, _ := newTestServer(t)
	if err := srv.store.SetBudget(t.Context(), Budget{UserID: user.ID, MinuteLimit: 0, DayLimit: 0}); err != nil {
		t.Fatalf("set budget: %v", err)
	}
	key, err := srv.CreateKey(t.Context(), user.ID, "agent")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	backend := roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	mux := hostedMountWithBackend(t, srv, backend)
	endpoint := httptest.NewServer(mux)
	t.Cleanup(endpoint.Close)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: endpoint.URL + "/mcp",
			HTTPClient: &http.Client{Transport: bearer(key)}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_line_status"}); err != nil {
		t.Fatalf("call: %v", err)
	}
	if n, _ := srv.budgets.refused(user.ID); n == 0 {
		t.Fatal("test mount spent no budget, want the gate to count the call")
	}
}
