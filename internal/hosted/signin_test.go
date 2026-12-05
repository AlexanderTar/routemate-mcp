package hosted

import (
	"crypto/rand"
	"crypto/rsa"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

const testOrigin = "https://auth.example.com"

// browser keeps cookies between requests, as a user's browser would.
type browser struct {
	srv     *Server
	cookies map[string]*http.Cookie
}

func newBrowser(srv *Server) *browser {
	return &browser{srv: srv, cookies: map[string]*http.Cookie{}}
}

func (b *browser) get(target string) *httptest.ResponseRecorder {
	return b.do(httptest.NewRequest(http.MethodGet, absolute(target), nil))
}

func (b *browser) post(target string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, absolute(target), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.do(req)
}

func absolute(target string) string {
	if strings.HasPrefix(target, "/") {
		return testOrigin + target
	}
	return target
}

func (b *browser) do(req *http.Request) *httptest.ResponseRecorder {
	for _, c := range b.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	b.srv.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
			continue
		}
		b.cookies[c.Name] = c
	}
	return rec
}

// signedIn reports whether the browser holds a session that opens /apps.
func (b *browser) signedIn() bool { return b.get("/apps").Code == http.StatusOK }

var (
	formPattern  = regexp.MustCompile(`(?s)<form[^>]*\saction="([^"]*)"[^>]*>(.*?)</form>`)
	inputPattern = regexp.MustCompile(`<input[^>]*>`)
	attrPattern  = regexp.MustCompile(`([a-z-]+)="([^"]*)"`)
)

// formFields returns what a browser would submit from the page's form with
// the given action before the user types anything: every named input.
func formFields(t *testing.T, body, action string) url.Values {
	t.Helper()
	for _, form := range formPattern.FindAllStringSubmatch(body, -1) {
		if form[1] != action {
			continue
		}
		values := url.Values{}
		for _, input := range inputPattern.FindAllString(form[2], -1) {
			attrs := map[string]string{}
			for _, a := range attrPattern.FindAllStringSubmatch(input, -1) {
				attrs[a[1]] = html.UnescapeString(a[2])
			}
			if attrs["name"] != "" {
				values.Set(attrs["name"], attrs["value"])
			}
		}
		return values
	}
	t.Fatalf("no form posting to %s in %q", action, body)
	return nil
}

// signInHarness is a production-constructed server with fake Firebase keys,
// mail sender and billing hook.
type signInHarness struct {
	srv    *Server
	client Client
	sender *fakeSender
	key    *rsa.PrivateKey
	now    time.Time
}

func newSignInHarness(t *testing.T) *signInHarness {
	t.Helper()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	client, err := store.CreateClient(t.Context(), []string{"https://app.example.com/callback"})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	// The bearer middleware checks token expiry against the wall clock, so the
	// fake clock starts at the real time.
	h := &signInHarness{client: client, sender: &fakeSender{}, key: key, now: time.Now().UTC().Truncate(time.Second)}
	h.srv = New(store, Options{
		BaseURL:         testOrigin,
		FirebaseProject: "routemate-city",
		EmailSender:     h.sender,
		BillingHook:     &fakeBilling{},
	})
	h.srv.firebaseKeys = map[string]*rsa.PublicKey{"testkid": &key.PublicKey}
	clock := func() time.Time { return h.now }
	h.srv.now = clock
	store.now = clock
	return h
}

func (h *signInHarness) idToken(t *testing.T, uid, email string, verified bool, exp time.Time) string {
	t.Helper()
	return mintFirebaseToken(t, h.key, "testkid", "routemate-city", "routemate-city", uid, email, verified, h.now, exp)
}

// TestSignInAndConsent walks a client through authorize, sign-in with a
// Firebase ID token, consent and the code exchange, all over HTTP.
func TestSignInAndConsent(t *testing.T) {
	h := newSignInHarness(t)
	for _, provider := range []struct{ name, uid, email string }{
		{"google", "google-uid", "sam@example.com"},
		{"apple", "apple-uid", "relay@privaterelay.appleid.com"},
	} {
		t.Run(provider.name, func(t *testing.T) {
			b := newBrowser(h.srv)
			rec := b.get(pathEscapeQuery(authorizeTarget(h.client)))
			if rec.Code != http.StatusFound {
				t.Fatalf("authorize status = %d, want 302 to sign-in", rec.Code)
			}

			page := b.get(rec.Header().Get("Location"))
			if page.Code != http.StatusOK {
				t.Fatalf("sign-in page status = %d", page.Code)
			}
			form := formFields(t, page.Body.String(), "/signin/token")
			form.Set("id_token", h.idToken(t, provider.uid, provider.email, true, h.now.Add(time.Hour)))
			rec = b.post("/signin/token", form)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("token sign-in status = %d, want 303 (body %q)", rec.Code, rec.Body.String())
			}

			consent := b.get(rec.Header().Get("Location"))
			if consent.Code != http.StatusOK {
				t.Fatalf("consent status = %d (location %q)", consent.Code, rec.Header().Get("Location"))
			}
			decision := formFields(t, consent.Body.String(), "/authorize")
			decision.Set("decision", "allow")
			rec = b.post("/authorize", decision)
			if rec.Code != http.StatusFound {
				t.Fatalf("allow status = %d, want 302", rec.Code)
			}
			back, err := url.Parse(rec.Header().Get("Location"))
			if err != nil {
				t.Fatalf("parse location: %v", err)
			}
			if back.Host != "app.example.com" || back.Query().Get("state") != "xyz" {
				t.Fatalf("redirected to %q, want the client with its state", back)
			}

			code, pair := postForm(t, h.srv, "/token", url.Values{
				"grant_type":    {"authorization_code"},
				"code":          {back.Query().Get("code")},
				"redirect_uri":  {"https://app.example.com/callback"},
				"client_id":     {h.client.ID},
				"code_verifier": {testVerifier},
			})
			if code != http.StatusOK || tokenGuardStatus(t, h.srv, pair.AccessToken) != http.StatusOK {
				t.Fatalf("issued token unusable: exchange status %d", code)
			}
			user, err := h.srv.store.GetUserByFirebaseUID(t.Context(), provider.uid)
			if err != nil || user.Email != provider.email {
				t.Fatalf("users row = %+v, %v", user, err)
			}
		})
	}
}

// TestIDTokenSignInRefusals proves nothing signs a browser in without a
// valid, verified ID token and this browser's sign-in CSRF token.
func TestIDTokenSignInRefusals(t *testing.T) {
	h := newSignInHarness(t)
	valid := func() string { return h.idToken(t, "uid-1", "sam@example.com", true, h.now.Add(time.Hour)) }
	otherBrowser := formFields(t, newBrowser(h.srv).get("/signin").Body.String(), "/signin/token").Get("csrf_token")

	cases := []struct {
		name  string
		token string
		csrf  func(own string) string
		want  int
	}{
		{"no csrf", valid(), func(string) string { return "" }, http.StatusForbidden},
		{"another browser's csrf", valid(), func(string) string { return otherBrowser }, http.StatusForbidden},
		{"expired token", h.idToken(t, "uid-1", "sam@example.com", true, h.now.Add(-time.Minute)), nil, http.StatusUnauthorized},
		{"unverified email", h.idToken(t, "uid-2", "victim@example.com", false, h.now.Add(time.Hour)), nil, http.StatusUnauthorized},
		{"not a token", "nonsense", nil, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newBrowser(h.srv)
			form := formFields(t, b.get("/signin").Body.String(), "/signin/token")
			form.Set("id_token", tc.token)
			if tc.csrf != nil {
				form.Set("csrf_token", tc.csrf(form.Get("csrf_token")))
			}
			if rec := b.post("/signin/token", form); rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if b.signedIn() {
				t.Fatal("refused sign-in left a session")
			}
		})
	}
}

// TestSignInNextStaysOnSite proves sign-in only ever redirects to a path on
// this site.
func TestSignInNextStaysOnSite(t *testing.T) {
	h := newSignInHarness(t)
	for next, want := range map[string]string{
		"":                            "/apps",
		"/authorize?client_id=c&a=b":  "/authorize?client_id=c&a=b",
		"https://evil.example.com/x":  "/apps",
		"//evil.example.com/x":        "/apps",
		`/\evil.example.com`:          "/apps",
		"/\t/evil.example.com":        "/apps",
		"javascript:alert(1)":         "/apps",
		"evil.example.com":            "/apps",
		"https:evil.example.com/path": "/apps",
	} {
		t.Run(next, func(t *testing.T) {
			b := newBrowser(h.srv)
			form := formFields(t, b.get("/signin?next="+url.QueryEscape(next)).Body.String(), "/signin/token")
			form.Set("id_token", h.idToken(t, "uid-next", "next@example.com", true, h.now.Add(time.Hour)))
			// A hostile page can post any next value, not only the rendered one.
			form.Set("next", next)
			rec := b.post("/signin/token", form)
			if got := rec.Header().Get("Location"); got != want {
				t.Fatalf("Location = %q, want %q (status %d)", got, want, rec.Code)
			}
		})
	}
}

// requestLink submits the email form and returns the link path that was
// mailed.
func requestLink(t *testing.T, h *signInHarness, b *browser, email, next string) string {
	t.Helper()
	form := formFields(t, b.get("/signin?next="+url.QueryEscape(next)).Body.String(), "/signin/email")
	form.Set("email", email)
	sent := len(h.sender.link)
	if rec := b.post("/signin/email", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("email request status = %d (body %q)", rec.Code, rec.Body.String())
	}
	if len(h.sender.link) != sent+1 || h.sender.to[sent] != email {
		t.Fatalf("mailed to %v, want one more mail to %q", h.sender.to, email)
	}
	path, ok := strings.CutPrefix(h.sender.link[sent], testOrigin)
	if !ok {
		t.Fatalf("link %q is not on this site", h.sender.link[sent])
	}
	return path
}

func TestEmailLinkOverHTTP(t *testing.T) {
	t.Run("same browser finishes once and returns to next", func(t *testing.T) {
		h := newSignInHarness(t)
		b := newBrowser(h.srv)
		next := pathEscapeQuery(authorizeTarget(h.client))
		link := requestLink(t, h, b, "sam@example.com", next)

		// A mail scanner opening the link first must not use it up.
		if rec := newBrowser(h.srv).get(link); rec.Code != http.StatusOK {
			t.Fatalf("scanner open status = %d", rec.Code)
		}
		page := b.get(link)
		if page.Code != http.StatusOK || b.signedIn() {
			t.Fatalf("opening the link: status %d, signed in %v; want a confirm page only", page.Code, b.signedIn())
		}
		form := formFields(t, page.Body.String(), "/signin/email/finish")
		rec := b.post("/signin/email/finish", form)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != next {
			t.Fatalf("finish = %d to %q, want 303 to %q", rec.Code, rec.Header().Get("Location"), next)
		}
		if !b.signedIn() {
			t.Fatal("finish left the browser signed out")
		}
		if rec := b.post("/signin/email/finish", form); rec.Code != http.StatusBadRequest {
			t.Fatalf("reused link status = %d, want 400", rec.Code)
		}
		if rec := b.get(link); rec.Code != http.StatusBadRequest {
			t.Fatalf("reopened used link status = %d, want 400", rec.Code)
		}
	})

	t.Run("another browser must name the address", func(t *testing.T) {
		h := newSignInHarness(t)
		link := requestLink(t, h, newBrowser(h.srv), "sam@example.com", "")
		phone := newBrowser(h.srv)
		form := formFields(t, phone.get(link).Body.String(), "/signin/email/finish")
		for _, wrong := range []string{"", "mallory@example.com"} {
			form.Set("email", wrong)
			if rec := phone.post("/signin/email/finish", form); rec.Code != http.StatusBadRequest {
				t.Fatalf("email %q: status = %d, want 400", wrong, rec.Code)
			}
			if phone.signedIn() {
				t.Fatalf("email %q signed the browser in", wrong)
			}
		}
		form.Set("email", "Sam@Example.com")
		rec := phone.post("/signin/email/finish", form)
		if rec.Code != http.StatusSeeOther || !phone.signedIn() {
			t.Fatalf("right address: status %d, signed in %v", rec.Code, phone.signedIn())
		}
	})

	t.Run("forms need this browser's CSRF token", func(t *testing.T) {
		h := newSignInHarness(t)
		b := newBrowser(h.srv)
		form := formFields(t, b.get("/signin").Body.String(), "/signin/email")
		form.Set("email", "sam@example.com")
		form.Set("csrf_token", "rm_csrf_forged")
		if rec := b.post("/signin/email", form); rec.Code != http.StatusForbidden || len(h.sender.to) != 0 {
			t.Fatalf("forged send = %d with %d mails, want 403 and none", rec.Code, len(h.sender.to))
		}

		link := requestLink(t, h, b, "sam@example.com", "")
		finish := formFields(t, b.get(link).Body.String(), "/signin/email/finish")
		finish.Set("csrf_token", "")
		if rec := b.post("/signin/email/finish", finish); rec.Code != http.StatusForbidden || b.signedIn() {
			t.Fatalf("finish without csrf = %d, signed in %v", rec.Code, b.signedIn())
		}
	})

	t.Run("bad addresses send nothing", func(t *testing.T) {
		h := newSignInHarness(t)
		b := newBrowser(h.srv)
		for _, email := range []string{"", "not-an-email", "a@x.example, b@y.example", "Sam <sam@example.com>"} {
			form := formFields(t, b.get("/signin").Body.String(), "/signin/email")
			form.Set("email", email)
			if rec := b.post("/signin/email", form); rec.Code != http.StatusBadRequest || len(h.sender.to) != 0 {
				t.Fatalf("email %q: status %d with %d mails, want 400 and none", email, rec.Code, len(h.sender.to))
			}
		}
	})

	t.Run("expired link is refused", func(t *testing.T) {
		h := newSignInHarness(t)
		b := newBrowser(h.srv)
		link := requestLink(t, h, b, "sam@example.com", "")
		form := formFields(t, b.get(link).Body.String(), "/signin/email/finish")
		h.now = h.now.Add(EmailLinkLifetime + time.Minute)
		if rec := b.get(link); rec.Code != http.StatusBadRequest {
			t.Fatalf("open expired link status = %d, want 400", rec.Code)
		}
		if rec := b.post("/signin/email/finish", form); rec.Code != http.StatusBadRequest || b.signedIn() {
			t.Fatalf("finish expired link = %d, signed in %v", rec.Code, b.signedIn())
		}
	})
}
