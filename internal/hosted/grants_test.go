package hosted

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Unit 4 red: the user sees their connected apps (client name, host,
// connected, last used); revoking one turns its old access and refresh
// tokens into 401s.
func TestConnectedAppsRevoke(t *testing.T) {
	srv, user, client := newTestServer(t)
	fixed := time.Now().UTC().Truncate(time.Millisecond)
	srv.store.now = func() time.Time { return fixed }
	srv.now = func() time.Time { return fixed }
	if err := srv.store.SetClientName(t.Context(), client.ID, "Example App"); err != nil {
		t.Fatalf("set client name: %v", err)
	}

	_, pair := postForm(t, srv, "/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issueCode(t, srv, user, client)},
		"redirect_uri":  {"https://app.example.com/callback"},
		"client_id":     {client.ID},
		"code_verifier": {testVerifier},
	})

	grants, err := srv.ListGrants(t.Context(), user.ID)
	if err != nil {
		t.Fatalf("list grants: %v", err)
	}
	if len(grants) != 1 {
		t.Fatalf("grants = %d, want 1 (%+v)", len(grants), grants)
	}
	got := grants[0]
	if got.ClientID != client.ID || got.Name == "" || got.Host == "" {
		t.Fatalf("grant lacks client identity: %+v", got)
	}
	if !got.Connected || got.LastUsed.IsZero() {
		t.Fatalf("grant looks disconnected: %+v", got)
	}

	if status := tokenGuardStatus(t, srv, pair.AccessToken); status != http.StatusOK {
		t.Fatalf("pre-revoke access status = %d, want 200", status)
	}
	if err := srv.RevokeClient(t.Context(), user.ID, client.ID); err != nil {
		t.Fatalf("revoke client: %v", err)
	}
	if status := tokenGuardStatus(t, srv, pair.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("post-revoke access status = %d, want 401", status)
	}
	if code, _, _, _ := postFormFull(t, srv, "/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair.RefreshToken},
		"client_id":     {client.ID},
	}); code != http.StatusBadRequest {
		t.Fatalf("post-revoke refresh status = %d, want 400", code)
	}

	grants, err = srv.ListGrants(t.Context(), user.ID)
	if err != nil {
		t.Fatalf("list grants: %v", err)
	}
	if len(grants) != 1 || grants[0].Connected {
		t.Fatalf("grant still connected after revoke: %+v", grants)
	}

	t.Run("revoke over HTTP needs this session's CSRF", func(t *testing.T) {
		other, err := srv.store.CreateUser(t.Context(), "revokeother@example.com")
		if err != nil {
			t.Fatalf("create other user: %v", err)
		}
		_, live := postForm(t, srv, "/token", url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {issueCode(t, srv, user, client)},
			"redirect_uri":  {"https://app.example.com/callback"},
			"client_id":     {client.ID},
			"code_verifier": {testVerifier},
		})
		cookie := signInThroughSession(t, srv, user)
		for name, token := range map[string]string{
			"missing": "",
			"wrong":   "rm_csrf_forged",
			"foreign": consentToken(t, srv, client, signInThroughSession(t, srv, other)),
			"earlier": consentToken(t, srv, client, signInThroughSession(t, srv, user)),
		} {
			t.Run(name, func(t *testing.T) {
				form := url.Values{"client_id": {client.ID}, "csrf_token": {token}}
				rec := postWithCookie(srv, "/apps/revoke", form, cookie)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403", rec.Code)
				}
				if status := tokenGuardStatus(t, srv, live.AccessToken); status != http.StatusOK {
					t.Fatalf("refused revoke still cut the app off: %d", status)
				}
			})
		}
	})

	t.Run("revoke stops a code not yet exchanged", func(t *testing.T) {
		code := issueCode(t, srv, user, client)
		if err := srv.RevokeClient(t.Context(), user.ID, client.ID); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		if status, _ := postForm(t, srv, "/token", url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {code},
			"redirect_uri":  {"https://app.example.com/callback"},
			"client_id":     {client.ID},
			"code_verifier": {testVerifier},
		}); status != http.StatusBadRequest {
			t.Fatalf("exchange after revoke = %d, want 400", status)
		}
	})
}

// TestAppsPage proves the account's apps page lists each app with when it
// connected and was last used, and that its forms work as rendered.
func TestAppsPage(t *testing.T) {
	srv, user, client := newTestServer(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	srv.store.now = func() time.Time { return now }
	srv.now = func() time.Time { return now }
	if err := srv.store.SetClientName(t.Context(), client.ID, "Example App"); err != nil {
		t.Fatalf("set client name: %v", err)
	}
	_, pair := postForm(t, srv, "/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issueCode(t, srv, user, client)},
		"redirect_uri":  {"https://app.example.com/callback"},
		"client_id":     {client.ID},
		"code_verifier": {testVerifier},
	})
	connected := now
	now = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	status, rotated := postForm(t, srv, "/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair.RefreshToken},
		"client_id":     {client.ID},
	})
	if status != http.StatusOK {
		t.Fatalf("refresh status = %d", status)
	}

	grants, err := srv.ListGrants(t.Context(), user.ID)
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants = %+v, %v", grants, err)
	}
	if !grants[0].ConnectedAt.Equal(connected) || !grants[0].LastUsed.Equal(now) {
		t.Fatalf("connected %v, last used %v; want %v and %v", grants[0].ConnectedAt, grants[0].LastUsed, connected, now)
	}

	// A week on, so both days show as dates rather than as "today".
	now = now.AddDate(0, 0, 7)
	b := newBrowser(srv)
	cookie := signInThroughSession(t, srv, user)
	b.cookies[cookie.Name] = cookie
	body := b.get("/apps").Body.String()
	for _, want := range []string{"app.example.com", "28 Nov 2026", "2 Dec 2026"} {
		if !strings.Contains(body, want) {
			t.Fatalf("apps page does not show %q: %s", want, body)
		}
	}

	if rec := b.post("/apps/revoke", formFields(t, body, "/apps/revoke")); rec.Code != http.StatusFound {
		t.Fatalf("revoke form status = %d", rec.Code)
	}
	if got := tokenGuardStatus(t, srv, rotated.AccessToken); got != http.StatusUnauthorized {
		t.Fatalf("revoked app still gets %d", got)
	}
	confirm := b.get("/account/delete").Body.String()
	if rec := b.post("/account/delete", formFields(t, confirm, "/account/delete")); rec.Code != http.StatusFound {
		t.Fatalf("delete form status = %d", rec.Code)
	}
	if _, err := srv.store.GetUser(t.Context(), user.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("account survives its delete form: %v", err)
	}
}
