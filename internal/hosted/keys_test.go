package hosted

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// keyPattern finds a personal API key on a page.
var keyPattern = regexp.MustCompile(`rm_key_[A-Za-z0-9_-]{43}`)

// signedInBrowser is a browser holding a fresh session for user.
func signedInBrowser(t *testing.T, srv *Server, user User) *browser {
	t.Helper()
	b := newBrowser(srv)
	cookie := signInThroughSession(t, srv, user)
	b.cookies[cookie.Name] = cookie
	return b
}

// createKey makes a key through the account page and returns it with the
// page that showed it.
func createKey(t *testing.T, b *browser, name string) (key, page string) {
	t.Helper()
	form := formFields(t, b.get("/apps").Body.String(), "/account/keys")
	form.Set("name", name)
	rec := b.post("/account/keys", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("create key status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	page = rec.Body.String()
	key = keyPattern.FindString(page)
	if key == "" {
		t.Fatalf("created key is not shown: %s", page)
	}
	return key, page
}

// A personal API key is shown once, stored only as a hash, opens /mcp as
// its owner, and stops working when revoked.
func TestPersonalAPIKeys(t *testing.T) {
	srv, user, _ := newTestServer(t)
	b := signedInBrowser(t, srv, user)

	key, page := createKey(t, b, "My laptop")

	var seen AuthInfo
	guarded := srv.RequireAuth(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen, _ = AuthOf(r)
	}))
	rec := httptest.NewRecorder()
	guarded.ServeHTTP(rec, bearerRequest(key))
	if rec.Code != http.StatusOK || seen.UserID != user.ID {
		t.Fatalf("guard with key = %d as %q, want 200 as %q", rec.Code, seen.UserID, user.ID)
	}

	var raw int
	if err := srv.store.db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM api_keys WHERE instr(key_hash, ?) > 0 OR instr(name, ?) > 0`, key, key).Scan(&raw); err != nil {
		t.Fatalf("scan keys: %v", err)
	}
	if raw != 0 {
		t.Fatal("the key is stored in the clear")
	}

	listed := b.get("/apps").Body.String()
	if !strings.Contains(listed, "My laptop") || keyPattern.MatchString(listed) {
		t.Fatalf("account page must name the key and never show it again: %s", listed)
	}
	if !strings.Contains(page, "My laptop") {
		t.Fatalf("new key page does not name the key: %s", page)
	}
	row, err := srv.store.GetAPIKey(t.Context(), hashSecret(key))
	if err != nil || row.LastUsedAt == nil {
		t.Fatalf("use of the key is not recorded: %+v, %v", row, err)
	}

	t.Run("another account cannot revoke it", func(t *testing.T) {
		other, err := srv.store.CreateUser(t.Context(), "otherkeys@example.com")
		if err != nil {
			t.Fatalf("create other user: %v", err)
		}
		intruder := signedInBrowser(t, srv, other)
		theirs := intruder.get("/apps").Body.String()
		if strings.Contains(theirs, "My laptop") {
			t.Fatalf("another account sees the key: %s", theirs)
		}
		form := formFields(t, b.get("/apps").Body.String(), "/account/keys/revoke")
		form.Set("csrf_token", formFields(t, theirs, "/account/keys").Get("csrf_token"))
		intruder.post("/account/keys/revoke", form)
		if got := tokenGuardStatus(t, srv, key); got != http.StatusOK {
			t.Fatalf("another account's revoke cut the key off: %d", got)
		}
	})

	t.Run("forms need this session's CSRF", func(t *testing.T) {
		for _, action := range []string{"/account/keys", "/account/keys/revoke"} {
			form := formFields(t, b.get("/apps").Body.String(), action)
			form.Set("name", "forged")
			form.Set("csrf_token", "rm_csrf_forged")
			if rec := b.post(action, form); rec.Code != http.StatusForbidden {
				t.Fatalf("%s with a forged token = %d, want 403", action, rec.Code)
			}
		}
		if strings.Contains(b.get("/apps").Body.String(), "forged") {
			t.Fatal("a refused create still made a key")
		}
		if got := tokenGuardStatus(t, srv, key); got != http.StatusOK {
			t.Fatalf("a refused revoke cut the key off: %d", got)
		}
	})

	t.Run("signed out is sent to sign in", func(t *testing.T) {
		for _, action := range []string{"/account/keys", "/account/keys/revoke"} {
			rec := newBrowser(srv).post(action, url.Values{"name": {"x"}})
			if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/signin") {
				t.Fatalf("%s signed out = %d %q, want a redirect to sign-in", action, rec.Code, rec.Header().Get("Location"))
			}
		}
	})

	t.Run("a name is required and bounded", func(t *testing.T) {
		for _, name := range []string{"", "   ", strings.Repeat("n", 65)} {
			form := formFields(t, b.get("/apps").Body.String(), "/account/keys")
			form.Set("name", name)
			rec := b.post("/account/keys", form)
			if rec.Code != http.StatusBadRequest || keyPattern.MatchString(rec.Body.String()) {
				t.Fatalf("name %q: status %d, want 400 and no key", name, rec.Code)
			}
		}
	})

	t.Run("revoked key is refused", func(t *testing.T) {
		rec := b.post("/account/keys/revoke", formFields(t, b.get("/apps").Body.String(), "/account/keys/revoke"))
		if rec.Code != http.StatusFound {
			t.Fatalf("revoke status = %d, want 302", rec.Code)
		}
		if got := tokenGuardStatus(t, srv, key); got != http.StatusUnauthorized {
			t.Fatalf("revoked key = %d, want 401", got)
		}
		if strings.Contains(b.get("/apps").Body.String(), "My laptop") {
			t.Fatal("revoked key still listed")
		}
	})
}
