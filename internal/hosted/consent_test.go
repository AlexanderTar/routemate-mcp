package hosted

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// consentServer returns a server with session auth and no fixed user.
func consentServer(t *testing.T) (*Server, User, Client) {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	fixed := time.Now().UTC().Truncate(time.Millisecond)
	s.now = func() time.Time { return fixed }
	user, err := s.CreateUser(t.Context(), "consentuser@example.com")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	client, err := s.CreateClient(t.Context(), []string{"https://app.example.com/callback"})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	srv := &Server{
		store:           s,
		userOf:          func(*http.Request) (string, bool) { return "", false },
		BaseURL:         "https://auth.example.com",
		firebaseProject: "routemate-city",
	}
	srv.now = func() time.Time { return fixed }
	return srv, user, client
}

// signInThroughSession starts a session like a sign-in completion would and
// returns the session cookie.
func signInThroughSession(t *testing.T, srv *Server, user User) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "https://auth.example.com/signin", nil)
	rec := httptest.NewRecorder()
	if err := srv.StartSession(rec, req, user.ID); err != nil {
		t.Fatalf("start session: %v", err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("no session cookie set")
	}
	return cookies[0]
}

// authorizeTarget builds an authorize URL for the client.
func authorizeTarget(client Client) string {
	return "/authorize?client_id=" + client.ID +
		"&redirect_uri=https://app.example.com/callback" +
		"&code_challenge=" + testChallenge +
		"&code_challenge_method=S256&response_type=code&state=xyz"
}

// csrfFromBody extracts the CSRF token value from a consent page.
func csrfFromBody(t *testing.T, body string) string {
	t.Helper()
	const marker = `name="csrf_token" value="`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatalf("consent page lacks csrf_token (body %q)", body)
	}
	rest := body[i+len(marker):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		t.Fatalf("unterminated csrf_token (body %q)", body)
	}
	return rest[:j]
}

// consentToken renders the consent page for a session and returns the CSRF
// token that session's forms carry.
func consentToken(t *testing.T, srv *Server, client Client, cookie *http.Cookie) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "https://auth.example.com"+pathEscapeQuery(authorizeTarget(client)), nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("consent render status = %d, want 200", rec.Code)
	}
	return csrfFromBody(t, rec.Body.String())
}

// postWithCookie posts a form to the server as a browser holding cookies would.
func postWithCookie(srv *Server, path string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "https://auth.example.com"+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

// Unit 3 red: sessions gate authorize, consent approves or denies with
// CSRF, and the consent page refuses framing.
func TestSessionConsentFlow(t *testing.T) {
	srv, user, client := consentServer(t)

	t.Run("unauthenticated authorize redirects to sign-in", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://auth.example.com"+pathEscapeQuery(authorizeTarget(client)), nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("status = %d, want 302 to sign-in", rec.Code)
		}
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "/signin") {
			t.Fatalf("redirect %q is not to sign-in", loc)
		}
	})

	t.Run("authenticated authorize renders unframed consent", func(t *testing.T) {
		cookie := signInThroughSession(t, srv, user)
		req := httptest.NewRequest(http.MethodGet, "https://auth.example.com"+pathEscapeQuery(authorizeTarget(client)), nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 consent page", rec.Code)
		}
		if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
			t.Fatalf("CSP %q lacks frame-ancestors 'none'", got)
		}
		csrfFromBody(t, rec.Body.String())
	})

	t.Run("decision needs this session's CSRF", func(t *testing.T) {
		other, err := srv.store.CreateUser(t.Context(), "otheruser@example.com")
		if err != nil {
			t.Fatalf("create other user: %v", err)
		}
		cookie := signInThroughSession(t, srv, user)
		for name, token := range map[string]string{
			"missing": "",
			"wrong":   "rm_csrf_forged",
			"foreign": consentToken(t, srv, client, signInThroughSession(t, srv, other)),
			"earlier": consentToken(t, srv, client, signInThroughSession(t, srv, user)),
		} {
			t.Run(name, func(t *testing.T) {
				rec := postWithCookie(srv, "/authorize", url.Values{
					"client_id":             {client.ID},
					"redirect_uri":          {"https://app.example.com/callback"},
					"code_challenge":        {testChallenge},
					"code_challenge_method": {"S256"},
					"decision":              {"allow"},
					"csrf_token":            {token},
				}, cookie)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403", rec.Code)
				}
			})
		}
	})

	t.Run("consent token stays valid across renders", func(t *testing.T) {
		cookie := signInThroughSession(t, srv, user)
		render := func() string {
			req := httptest.NewRequest(http.MethodGet, "https://auth.example.com"+pathEscapeQuery(authorizeTarget(client)), nil)
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("render status = %d, want 200", rec.Code)
			}
			return csrfFromBody(t, rec.Body.String())
		}
		first, second := render(), render()
		if first != second {
			t.Fatalf("second render invalidated the first form")
		}
		form := url.Values{
			"client_id":             {client.ID},
			"redirect_uri":          {"https://app.example.com/callback"},
			"code_challenge":        {testChallenge},
			"code_challenge_method": {"S256"},
			"state":                 {"xyz"},
			"decision":              {"allow"},
			"csrf_token":            {first},
		}
		allow := httptest.NewRequest(http.MethodPost, "https://auth.example.com/authorize",
			strings.NewReader(form.Encode()))
		allow.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		allow.AddCookie(cookie)
		allowRec := httptest.NewRecorder()
		srv.ServeHTTP(allowRec, allow)
		if allowRec.Code != http.StatusFound {
			t.Fatalf("status = %d, want 302 with code", allowRec.Code)
		}
	})

	t.Run("deny returns error to client", func(t *testing.T) {
		cookie := signInThroughSession(t, srv, user)
		req := httptest.NewRequest(http.MethodGet, "https://auth.example.com"+pathEscapeQuery(authorizeTarget(client)), nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		csrf := csrfFromBody(t, rec.Body.String())
		form := url.Values{
			"client_id":             {client.ID},
			"redirect_uri":          {"https://app.example.com/callback"},
			"code_challenge":        {testChallenge},
			"code_challenge_method": {"S256"},
			"state":                 {"xyz"},
			"decision":              {"deny"},
			"csrf_token":            {csrf},
		}
		deny := httptest.NewRequest(http.MethodPost, "https://auth.example.com/authorize",
			strings.NewReader(form.Encode()))
		deny.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		deny.AddCookie(cookie)
		denyRec := httptest.NewRecorder()
		srv.ServeHTTP(denyRec, deny)
		if denyRec.Code != http.StatusFound {
			t.Fatalf("status = %d, want 302 back to client", denyRec.Code)
		}
		if loc := denyRec.Header().Get("Location"); !strings.Contains(loc, "error=access_denied") {
			t.Fatalf("redirect %q lacks access_denied", loc)
		}
	})

	t.Run("allow with CSRF issues code", func(t *testing.T) {
		cookie := signInThroughSession(t, srv, user)
		req := httptest.NewRequest(http.MethodGet, "https://auth.example.com"+pathEscapeQuery(authorizeTarget(client)), nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		csrf := csrfFromBody(t, rec.Body.String())
		form := url.Values{
			"client_id":             {client.ID},
			"redirect_uri":          {"https://app.example.com/callback"},
			"code_challenge":        {testChallenge},
			"code_challenge_method": {"S256"},
			"state":                 {"xyz"},
			"decision":              {"allow"},
			"csrf_token":            {csrf},
		}
		allow := httptest.NewRequest(http.MethodPost, "https://auth.example.com/authorize",
			strings.NewReader(form.Encode()))
		allow.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		allow.AddCookie(cookie)
		allowRec := httptest.NewRecorder()
		srv.ServeHTTP(allowRec, allow)
		if allowRec.Code != http.StatusFound {
			t.Fatalf("status = %d, want 302 with code", allowRec.Code)
		}
		if loc := allowRec.Header().Get("Location"); !strings.Contains(loc, "code=") {
			t.Fatalf("redirect %q lacks code", loc)
		}
	})

	t.Run("sign-in rotates the session", func(t *testing.T) {
		first := signInThroughSession(t, srv, user)
		again := httptest.NewRequest(http.MethodGet, "https://auth.example.com/signin", nil)
		again.AddCookie(first)
		rec := httptest.NewRecorder()
		if err := srv.StartSession(rec, again, user.ID); err != nil {
			t.Fatalf("second start: %v", err)
		}
		second := rec.Result().Cookies()[0]
		if first.Value == second.Value {
			t.Fatal("session id reused across sign-in")
		}
		if _, err := srv.store.GetSession(t.Context(), hashSecret(first.Value)); err != ErrNotFound {
			t.Fatalf("old session survives rotation: %v", err)
		}
	})

	t.Run("session cookie carries flags", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://auth.example.com/signin", nil)
		rec := httptest.NewRecorder()
		if err := srv.StartSession(rec, req, user.ID); err != nil {
			t.Fatalf("start session: %v", err)
		}
		set := rec.Header().Get("Set-Cookie")
		for _, want := range []string{"HttpOnly", "Secure", "SameSite=Lax"} {
			if !strings.Contains(set, want) {
				t.Fatalf("Set-Cookie %q lacks %s", set, want)
			}
		}
	})

	t.Run("session cookie MaxAge follows the lifetime clock", func(t *testing.T) {
		srv2, user2, _ := consentServer(t)
		past := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		srv2.store.now = func() time.Time { return past }
		srv2.now = func() time.Time { return past }
		req := httptest.NewRequest(http.MethodGet, "https://auth.example.com/signin", nil)
		rec := httptest.NewRecorder()
		if err := srv2.StartSession(rec, req, user2.ID); err != nil {
			t.Fatalf("start session: %v", err)
		}
		cookies := rec.Result().Cookies()
		if len(cookies) == 0 {
			t.Fatal("no session cookie set")
		}
		if want := int(SessionLifetime.Seconds()); cookies[0].MaxAge != want {
			t.Fatalf("session MaxAge = %d, want lifetime %d", cookies[0].MaxAge, want)
		}
	})

	t.Run("consent names the client and where it returns", func(t *testing.T) {
		if err := srv.store.SetClientName(t.Context(), client.ID, "Example <Assistant>"); err != nil {
			t.Fatalf("set client name: %v", err)
		}
		b := newBrowser(srv)
		cookie := signInThroughSession(t, srv, user)
		b.cookies[cookie.Name] = cookie
		body := b.get(pathEscapeQuery(authorizeTarget(client))).Body.String()
		for _, want := range []string{"app.example.com", user.Email} {
			if !strings.Contains(body, want) {
				t.Fatalf("consent page does not show %q: %s", want, body)
			}
		}
		if strings.Contains(body, "Example &lt;Assistant&gt;") {
			t.Fatalf("consent page shows the app's self-chosen name: %s", body)
		}
	})

	t.Run("a decision after the session ended keeps the request", func(t *testing.T) {
		rec := newBrowser(srv).post("/authorize", url.Values{
			"client_id":             {client.ID},
			"redirect_uri":          {"https://app.example.com/callback"},
			"code_challenge":        {testChallenge},
			"code_challenge_method": {"S256"},
			"state":                 {"xyz"},
			"decision":              {"allow"},
		})
		to, err := url.Parse(rec.Header().Get("Location"))
		if err != nil || to.Path != "/signin" {
			t.Fatalf("redirect %q is not to sign-in", rec.Header().Get("Location"))
		}
		b := newBrowser(srv)
		cookie := signInThroughSession(t, srv, user)
		b.cookies[cookie.Name] = cookie
		if got := b.get(to.Query().Get("next")); got.Code != http.StatusOK {
			t.Fatalf("returning to %q gave %d, want the consent page", to.Query().Get("next"), got.Code)
		}
	})

	t.Run("no page with a form can be framed", func(t *testing.T) {
		b := newBrowser(srv)
		cookie := signInThroughSession(t, srv, user)
		b.cookies[cookie.Name] = cookie
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"consent":        b.get(pathEscapeQuery(authorizeTarget(client))),
			"sign-in":        b.get("/signin"),
			"connected apps": b.get("/apps"),
			"email confirm":  b.get("/signin/email/complete?token=unknown"),
			"delete":         b.post("/account/delete", url.Values{}),
		} {
			if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
				t.Fatalf("%s: CSP %q allows framing", name, got)
			}
		}
	})
}
