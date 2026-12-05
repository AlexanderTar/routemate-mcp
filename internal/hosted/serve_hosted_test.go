package hosted

import (
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AlexanderTar/routemate-mcp/internal/logging"
	"github.com/AlexanderTar/routemate-mcp/internal/mcpserver"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// hostedMount builds the serve --hosted HTTP stack the way runHosted does:
// the /mcp bearer guard wrapping the real MCP server beside the hosted
// pages server.
func hostedMount(t *testing.T, srv *Server) http.Handler {
	t.Helper()
	return hostedMountWithBackend(t, srv, roundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("hosted mount must answer without an upstream call")
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(`{}`))}, errors.New("hosted: no upstream in mount test")
	}))
}

// hostedMountWithBackend is hostedMount with the upstream double made
// explicit, so the end-to-end harness shares the wiring instead of copying
// it: both build the real MCP server tools and mount them with MountMCP.
// The client spends the caller's budget, the way production does.
func hostedMountWithBackend(t *testing.T, srv *Server, backend roundTrip) http.Handler {
	t.Helper()
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}),
		tfl.WithGate(srv.SpendUpstream))
	var tokenKey [32]byte
	if _, err := rand.Read(tokenKey[:]); err != nil {
		t.Fatalf("token key: %v", err)
	}
	tools := mcpserver.New(mcpserver.Config{Client: client, TokenKey: tokenKey[:]})
	srv.AddMCPMiddleware(tools, logging.New(io.Discard), mcpserver.ToolNames())
	return srv.MountMCP(mcpserver.Handler(tools))
}

// TestServeHostedMount proves serve --hosted's wiring: health and the
// metadata documents answer through the outer mux, /mcp needs a live
// bearer token (its 401 names the metadata document), and unknown paths
// get the not-found page without swallowing /mcp or the discovery routes.
func TestServeHostedMount(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	fake := newFakeStripe(t)
	srv := New(store, Options{
		BaseURL:     "https://routemate.city",
		EmailSender: &fakeSender{},
		Stripe:      StripeConfig{SecretKey: "sk_test_fake", WebhookSecret: testWebhookSecret, apiURL: fake.url},
	})
	mux := hostedMount(t, srv)

	serve := func(method, target string, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://routemate.city"+target, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	t.Run("healthz answers", func(t *testing.T) {
		rec := serve(http.MethodGet, "/healthz", "")
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
			t.Fatalf("GET /healthz = %d %q, want 200 {\"ok\":true}", rec.Code, rec.Body.String())
		}
	})

	t.Run("metadata documents answer", func(t *testing.T) {
		for _, path := range []string{
			"/.well-known/oauth-authorization-server",
			"/.well-known/oauth-protected-resource",
			"/.well-known/oauth-protected-resource/mcp",
		} {
			rec := serve(http.MethodGet, path, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, want 200", path, rec.Code)
			}
		}
	})

	t.Run("mcp without a token is 401 with a metadata link", func(t *testing.T) {
		rec := serve(http.MethodPost, "/mcp", `{}`)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("POST /mcp = %d, want 401", rec.Code)
		}
		if challenge := rec.Header().Get("WWW-Authenticate"); !strings.Contains(challenge, ".well-known/oauth-protected-resource") {
			t.Fatalf("challenge %q lacks the metadata link", challenge)
		}
	})

	t.Run("unknown paths get the not-found page", func(t *testing.T) {
		for _, path := range []string{"/no-such-page", "/.well-known/openid-configuration"} {
			rec := serve(http.MethodGet, path, "")
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s = %d, want 404", path, rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "text/html") {
				t.Fatalf("GET %s content type = %q, want the not-found page", path, got)
			}
		}
	})
}

// A person who opens the connector address in a browser goes to the home
// page. An MCP client, or anything carrying credentials, keeps the 401 that
// starts sign-in.
func TestMCPRedirectsBrowsers(t *testing.T) {
	mux := hostedMount(t, mailServer(t, "https://routemate.city"))
	const browser = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	for _, tt := range []struct {
		name, method, accept, authorization string
		redirect                            bool
	}{
		{name: "browser", method: http.MethodGet, accept: browser, redirect: true},
		{name: "event stream", method: http.MethodGet, accept: "text/event-stream"},
		{name: "html and event stream", method: http.MethodGet, accept: "text/html, text/event-stream"},
		{name: "no Accept", method: http.MethodGet},
		{name: "any type", method: http.MethodGet, accept: "*/*"},
		{name: "bearer token", method: http.MethodGet, accept: browser, authorization: "Bearer nope"},
		{name: "other credentials", method: http.MethodGet, accept: browser, authorization: "Basic bm9wZQ=="},
		{name: "POST", method: http.MethodPost, accept: browser},
		{name: "DELETE", method: http.MethodDelete, accept: browser},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "https://routemate.city/mcp", nil)
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			if tt.authorization != "" {
				req.Header.Set("Authorization", tt.authorization)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if tt.redirect {
				if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
					t.Fatalf("%s /mcp = %d to %q, want 302 to /", tt.method, rec.Code, rec.Header().Get("Location"))
				}
				return
			}
			challenge := rec.Header().Get("WWW-Authenticate")
			if rec.Code != http.StatusUnauthorized || !strings.Contains(challenge, "resource_metadata=") ||
				!strings.Contains(challenge, "/.well-known/oauth-protected-resource") {
				t.Fatalf("%s /mcp = %d %q, want 401 with the metadata link", tt.method, rec.Code, challenge)
			}
		})
	}
}
