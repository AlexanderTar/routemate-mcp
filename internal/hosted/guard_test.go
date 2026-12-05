package hosted

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
)

// bearerRequest builds an /mcp request with an optional bearer token.
func bearerRequest(token string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "https://api.example.com/mcp", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

// TestMCPGuard proves /mcp needs a live access token and answers 401 with
// a metadata link otherwise.
func TestMCPGuard(t *testing.T) {
	srv, user, client := newTestServer(t)
	stub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("tool result"))
	})
	handler := srv.RequireAuth(stub)

	issueAccess := func() string {
		code := issueCode(t, srv, user, client)
		pair, err := srv.Exchange(t.Context(), code, testVerifier, client.ID,
			"https://app.example.com/callback")
		if err != nil {
			t.Fatalf("exchange: %v", err)
		}
		return pair.access
	}

	t.Run("missing token 401 with metadata link", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, bearerRequest(""))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		challenge := rec.Header().Get("WWW-Authenticate")
		if !strings.Contains(challenge, "resource_metadata=") ||
			!strings.Contains(challenge, ".well-known/oauth-protected-resource") {
			t.Fatalf("challenge %q lacks metadata link", challenge)
		}
	})

	t.Run("bad token 401 with metadata link", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, bearerRequest("rm_at_wrong"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		if !strings.Contains(rec.Header().Get("WWW-Authenticate"), "resource_metadata=") {
			t.Fatal("challenge lacks metadata link")
		}
	})

	t.Run("valid token reaches handler with identity", func(t *testing.T) {
		access := issueAccess()
		var seen AuthInfo
		var ok bool
		probing := srv.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen, ok = AuthOf(r)
			_, _ = w.Write([]byte("tool result"))
		}))
		rec := httptest.NewRecorder()
		probing.ServeHTTP(rec, bearerRequest(access))
		if rec.Code != http.StatusOK || rec.Body.String() != "tool result" {
			t.Fatalf("status = %d body = %q, want 200 tool result", rec.Code, rec.Body.String())
		}
		if !ok || seen.UserID != user.ID || seen.ClientID != client.ID {
			t.Fatalf("identity = %+v ok=%v, want user %s client %s", seen, ok, user.ID, client.ID)
		}
	})

	t.Run("refresh token is not an access token", func(t *testing.T) {
		code := issueCode(t, srv, user, client)
		pair, err := srv.Exchange(t.Context(), code, testVerifier, client.ID,
			"https://app.example.com/callback")
		if err != nil {
			t.Fatalf("exchange: %v", err)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, bearerRequest(pair.refresh))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("expired and revoked tokens fail", func(t *testing.T) {
		then := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
		srv.store.now = func() time.Time { return then }
		srv.now = func() time.Time { return then }
		code := issueCode(t, srv, user, client)
		pair, err := srv.Exchange(t.Context(), code, testVerifier, client.ID,
			"https://app.example.com/callback")
		if err != nil {
			t.Fatalf("exchange: %v", err)
		}
		later := then.Add(2 * time.Hour)
		srv.store.now = func() time.Time { return later }
		srv.now = func() time.Time { return later }
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, bearerRequest(pair.access))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expired status = %d, want 401", rec.Code)
		}

		live := time.Now().UTC().Truncate(time.Millisecond)
		srv.store.now = func() time.Time { return live }
		srv.now = func() time.Time { return live }
		fresh := issueAccess()
		if err := srv.Revoke(t.Context(), fresh); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, bearerRequest(fresh))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("revoked status = %d, want 401", rec.Code)
		}
	})
}

// TestRequestLogScrubbed proves the request log never carries tokens, keys,
// places or coordinates.
func TestRequestLogScrubbed(t *testing.T) {
	srv, user, client := newTestServer(t)
	code := issueCode(t, srv, user, client)
	pair, err := srv.Exchange(t.Context(), code, testVerifier, client.ID,
		"https://app.example.com/callback")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}

	secretPlace := "221B Baker Street"
	secretCoord := "51.5238,-0.1585"
	secretKey := "live-key-value-123"
	// note is not a listed key and the path carries a pair too: both must
	// still scrub via the coordinate regex, not just the key list.
	target := "https://api.example.com/mcp/51.5238,-0.1585?from=" + url.QueryEscape(secretPlace) +
		"&coords=" + url.QueryEscape(secretCoord) +
		"&note=" + url.QueryEscape("meet at 51.5238,-0.1585") +
		"&app_key=" + secretKey +
		"&code=" + url.QueryEscape(pair.access)

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	stub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := LogRequests(logger, stub)

	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Authorization", "Bearer "+pair.access)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	logged := buf.String()
	for _, secret := range []string{pair.access, secretPlace, "Baker", "51.5238", "-0.1585", secretKey} {
		if strings.Contains(logged, secret) {
			t.Fatalf("log leaks %q: %s", secret, logged)
		}
	}
	for _, want := range []string{`"method":"GET"`, `"status":200`, "/mcp"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("log lacks %q: %s", want, logged)
		}
	}
}

// TestMCPGuardSDKTokenInfo proves RequireAuth exposes the SDK TokenInfo
// with the user, client and expiry for downstream MCP handlers.
func TestMCPGuardSDKTokenInfo(t *testing.T) {
	srv, user, client := newTestServer(t)
	code := issueCode(t, srv, user, client)
	pair, err := srv.Exchange(t.Context(), code, testVerifier, client.ID,
		"https://app.example.com/callback")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	var got *auth.TokenInfo
	stub := srv.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = auth.TokenInfoFromContext(r.Context())
	}))
	rec := httptest.NewRecorder()
	stub.ServeHTTP(rec, bearerRequest(pair.access))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got == nil {
		t.Fatal("SDK TokenInfo missing from context")
	}
	if got.UserID != user.ID {
		t.Fatalf("TokenInfo.UserID = %q, want %q", got.UserID, user.ID)
	}
	if got.Expiration.IsZero() {
		t.Fatal("TokenInfo.Expiration missing")
	}
	if got.Extra["client_id"] != client.ID {
		t.Fatalf("TokenInfo.Extra client = %v, want %s", got.Extra["client_id"], client.ID)
	}
}

// TestMCPMetadataIgnoresHost proves the 401 challenge metadata link derives
// from the configured base URL, not the request Host.
func TestMCPMetadataIgnoresHost(t *testing.T) {
	srv, _, _ := newTestServer(t)
	meta := func(host string) string {
		stub := srv.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
		req := bearerRequest("")
		req.Host = host
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		stub.ServeHTTP(rec, req)
		return rec.Header().Get("WWW-Authenticate")
	}
	a, b := meta("auth.example.com"), meta("evil.example.com")
	if a != b {
		t.Fatalf("metadata follows Host: %q vs %q", a, b)
	}
	if !strings.Contains(a, "https://auth.example.com/.well-known/oauth-protected-resource") {
		t.Fatalf("metadata %q lacks configured base URL", a)
	}
}
