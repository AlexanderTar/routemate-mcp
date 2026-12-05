package hosted

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"
)

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
}

func postForm(t *testing.T, srv *Server, path string, form url.Values) (int, tokenResponse) {
	t.Helper()
	code, _, out, _ := postFormFull(t, srv, path, form)
	return code, out
}

func postFormFull(t *testing.T, srv *Server, path string, form url.Values) (int, http.Header, tokenResponse, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "https://auth.example.com"+path,
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	body := rec.Body.String()
	var out tokenResponse
	if rec.Code == http.StatusOK {
		if err := jsonv2.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode token response: %v (body %q)", err, body)
		}
	}
	return rec.Code, rec.Header(), out, body
}

func assertNoStore(t *testing.T, h http.Header, where string) {
	t.Helper()
	if got := h.Get("Cache-Control"); got == "" || !strings.Contains(got, "no-store") {
		t.Fatalf("%s Cache-Control = %q, want no-store", where, got)
	}
	if got := h.Get("Pragma"); got == "" || !strings.Contains(got, "no-cache") {
		t.Fatalf("%s Pragma = %q, want no-cache", where, got)
	}
}

func assertOAuthError(t *testing.T, body string, where string) {
	t.Helper()
	var v map[string]string
	if err := jsonv2.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%s error body not JSON: %v (%q)", where, err, body)
	}
	if v["error"] == "" {
		t.Fatalf("%s error body lacks error code: %q", where, body)
	}
}

func tokenGuardStatus(t *testing.T, srv *Server, token string) int {
	t.Helper()
	stub := srv.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	stub.ServeHTTP(rec, bearerRequest(token))
	return rec.Code
}

func issueCode(t *testing.T, srv *Server, user User, client Client) string {
	t.Helper()
	code, err := srv.Authorize(t.Context(), client.ID,
		"https://app.example.com/callback", testChallenge, "S256", user.ID)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	return code
}

// TestTokenExchange proves the code exchange, its replay defence and its
// verifier checks. Each case asserts the RFC 6749 JSON error and no-store.
func TestTokenExchange(t *testing.T) {
	srv, user, client := newTestServer(t)

	t.Run("valid exchange mints distinct tokens with no-store", func(t *testing.T) {
		form := url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {issueCode(t, srv, user, client)},
			"redirect_uri":  {"https://app.example.com/callback"},
			"client_id":     {client.ID},
			"code_verifier": {testVerifier},
		}
		code, h, first, _ := postFormFull(t, srv, "/token", form)
		if code != http.StatusOK {
			t.Fatalf("exchange status = %d, want 200", code)
		}
		if first.AccessToken == "" || first.RefreshToken == "" {
			t.Fatalf("empty tokens: %+v", first)
		}
		if first.AccessToken == first.RefreshToken {
			t.Fatal("access and refresh tokens must differ")
		}
		assertNoStore(t, h, "exchange")
	})

	t.Run("code replay burns the family", func(t *testing.T) {
		form := url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {issueCode(t, srv, user, client)},
			"redirect_uri":  {"https://app.example.com/callback"},
			"client_id":     {client.ID},
			"code_verifier": {testVerifier},
		}
		code, h, first, _ := postFormFull(t, srv, "/token", form)
		if code != http.StatusOK {
			t.Fatalf("exchange status = %d, want 200", code)
		}
		assertNoStore(t, h, "exchange")
		replay := form
		code, h, _, body := postFormFull(t, srv, "/token", replay)
		if code != http.StatusBadRequest {
			t.Fatalf("code replay status = %d, want 400", code)
		}
		assertNoStore(t, h, "replay")
		assertOAuthError(t, body, "replay")
		if got := tokenGuardStatus(t, srv, first.AccessToken); got != http.StatusUnauthorized {
			t.Fatalf("replayed family access status = %d, want 401", got)
		}
	})

	t.Run("wrong verifier rejected", func(t *testing.T) {
		code, h, _, body := postFormFull(t, srv, "/token", url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {issueCode(t, srv, user, client)},
			"redirect_uri":  {"https://app.example.com/callback"},
			"client_id":     {client.ID},
			"code_verifier": {"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		})
		if code != http.StatusBadRequest {
			t.Fatalf("wrong verifier status = %d, want 400", code)
		}
		assertNoStore(t, h, "wrong verifier")
		assertOAuthError(t, body, "wrong verifier")
	})

	t.Run("short verifier rejected", func(t *testing.T) {
		code, _, _, body := postFormFull(t, srv, "/token", url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {issueCode(t, srv, user, client)},
			"redirect_uri":  {"https://app.example.com/callback"},
			"client_id":     {client.ID},
			"code_verifier": {"short"},
		})
		if code != http.StatusBadRequest {
			t.Fatalf("short verifier status = %d, want 400", code)
		}
		assertOAuthError(t, body, "short verifier")
	})

	t.Run("expired codes do not exchange", func(t *testing.T) {
		past := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Millisecond)
		srv.store.now = func() time.Time { return past }
		srv.now = func() time.Time { return past }
		oldCode, err := srv.Authorize(t.Context(), client.ID,
			"https://app.example.com/callback", testChallenge, "S256", user.ID)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		srv.store.now = func() time.Time { return past.Add(2 * time.Minute) }
		srv.now = func() time.Time { return past.Add(2 * time.Minute) }
		code, h, _, body := postFormFull(t, srv, "/token", url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {oldCode},
			"redirect_uri":  {"https://app.example.com/callback"},
			"client_id":     {client.ID},
			"code_verifier": {testVerifier},
		})
		if code != http.StatusBadRequest {
			t.Fatalf("expired code status = %d, want 400", code)
		}
		assertNoStore(t, h, "expired")
		assertOAuthError(t, body, "expired")
	})
}

// TestTokenRefreshRotationReuse proves rotation mints a fresh pair and reuse
// burns the whole family, including the rotated access token.
func TestTokenRefreshRotationReuse(t *testing.T) {
	srv, user, client := newTestServer(t)
	_, pair := postForm(t, srv, "/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issueCode(t, srv, user, client)},
		"redirect_uri":  {"https://app.example.com/callback"},
		"client_id":     {client.ID},
		"code_verifier": {testVerifier},
	})
	refreshForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair.RefreshToken},
		"client_id":     {client.ID},
	}
	code, h, rotated, _ := postFormFull(t, srv, "/token", refreshForm)
	if code != http.StatusOK {
		t.Fatalf("refresh status = %d, want 200", code)
	}
	assertNoStore(t, h, "refresh")
	if rotated.RefreshToken == pair.RefreshToken {
		t.Fatal("rotation must mint a fresh refresh token")
	}
	if got := tokenGuardStatus(t, srv, pair.AccessToken); got != http.StatusOK {
		t.Fatalf("pre-reuse original access status = %d, want 200", got)
	}
	code, h, _, body := postFormFull(t, srv, "/token", refreshForm)
	if code != http.StatusBadRequest {
		t.Fatalf("refresh reuse status = %d, want 400", code)
	}
	assertNoStore(t, h, "reuse")
	assertOAuthError(t, body, "reuse")
	burned := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rotated.RefreshToken},
		"client_id":     {client.ID},
	}
	if code, _, _, _ := postFormFull(t, srv, "/token", burned); code != http.StatusBadRequest {
		t.Fatalf("post-reuse refresh status = %d, want 400", code)
	}
	if got := tokenGuardStatus(t, srv, rotated.AccessToken); got != http.StatusUnauthorized {
		t.Fatalf("post-reuse rotated access status = %d, want 401", got)
	}
	if got := tokenGuardStatus(t, srv, pair.AccessToken); got != http.StatusUnauthorized {
		t.Fatalf("post-reuse original access status = %d, want 401", got)
	}
}

// TestTokenRevoke proves revocation of access tokens and unknown-token tolerance.
func TestTokenRevoke(t *testing.T) {
	srv, user, client := newTestServer(t)
	_, live := postForm(t, srv, "/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issueCode(t, srv, user, client)},
		"redirect_uri":  {"https://app.example.com/callback"},
		"client_id":     {client.ID},
		"code_verifier": {testVerifier},
	})
	revoke := func(token string) int {
		req := httptest.NewRequest(http.MethodPost, "https://auth.example.com/revoke",
			strings.NewReader(url.Values{"token": {token}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := revoke(live.AccessToken); code != http.StatusOK {
		t.Fatalf("revoke status = %d, want 200", code)
	}
	if code := revoke("rm_at_unknown"); code != http.StatusOK {
		t.Fatalf("revoke unknown status = %d, want 200", code)
	}
	stored, err := srv.store.GetToken(t.Context(), hashSecret(live.AccessToken))
	if err != nil {
		t.Fatalf("get revoked token: %v", err)
	}
	if stored.RevokedAt == nil {
		t.Fatal("revoked token not marked revoked")
	}
	if got := tokenGuardStatus(t, srv, live.AccessToken); got != http.StatusUnauthorized {
		t.Fatalf("revoked access status = %d, want 401", got)
	}
}
