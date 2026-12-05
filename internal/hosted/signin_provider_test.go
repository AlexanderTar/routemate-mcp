package hosted

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testGoogleClientID     = "test-client.apps.googleusercontent.com"
	testGoogleClientSecret = "test-google-secret-value"
	testFirebaseAPIKey     = "test-firebase-web-key"
)

// idpGrant is what a fake provider remembers about one consent.
type idpGrant struct{ provider, nonce, challenge, redirect string }

// fakeIDP stands in for Google, Apple and Firebase's Identity Toolkit. It
// holds their state and checks what each is sent, with no network.
type fakeIDP struct {
	t *testing.T
	h *signInHarness

	mu     sync.Mutex
	grants map[string]idpGrant // by authorization code
	next   int

	uid, email       string
	verified         bool
	nonceInToken     string // overrides the consented nonce when set
	laxNonce         bool   // Identity Toolkit leaves the nonce unchecked
	needConfirmation bool
	tokenError       string // body the token endpoint fails with
	idpError         string // body Identity Toolkit fails with

	appleKey *ecdsa.PrivateKey
	rawNonce string   // the last raw nonce Identity Toolkit was sent
	issued   []string // every code, token and secret that passed through
}

func (f *fakeIDP) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := httptest.NewRecorder()
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	switch req.URL.Host + req.URL.Path {
	case "oauth2.googleapis.com/token", "appleid.apple.com/auth/token":
		f.token(rec, req, body)
	case "identitytoolkit.googleapis.com/v1/accounts:signInWithIdp":
		f.signInWithIdp(rec, req, body)
	default:
		f.t.Errorf("unexpected outbound request to %s%s", req.URL.Host, req.URL.Path)
		rec.WriteHeader(http.StatusNotFound)
	}
	return rec.Result(), nil
}

func (f *fakeIDP) token(w http.ResponseWriter, req *http.Request, body []byte) {
	form, err := url.ParseQuery(string(body))
	if err != nil || req.Method != http.MethodPost {
		http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
		return
	}
	for _, name := range []string{"client_secret", "code_verifier"} {
		if v := form.Get(name); v != "" {
			f.issued = append(f.issued, v)
		}
	}
	if f.tokenError != "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, f.tokenError)
		return
	}
	grant, ok := f.grants[form.Get("code")]
	delete(f.grants, form.Get("code"))
	ok = ok && form.Get("grant_type") == "authorization_code" && form.Get("redirect_uri") == grant.redirect
	switch grant.provider {
	case "google":
		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		ok = ok && req.URL.Host == "oauth2.googleapis.com" &&
			form.Get("client_id") == testGoogleClientID &&
			form.Get("client_secret") == testGoogleClientSecret &&
			base64.RawURLEncoding.EncodeToString(sum[:]) == grant.challenge
	case "apple":
		ok = ok && req.URL.Host == "appleid.apple.com" && form.Get("client_id") == testAppleServicesID &&
			f.appleSecretValid(form.Get("client_secret"))
	default:
		ok = false
	}
	if !ok {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	nonce := grant.nonce
	if f.nonceInToken != "" {
		nonce = f.nonceInToken
	}
	claims, err := jsonv2.Marshal(map[string]any{"nonce": nonce, "email": f.email})
	if err != nil {
		f.t.Errorf("claims: %v", err)
	}
	idToken := "header." + base64.RawURLEncoding.EncodeToString(claims) + ".signature"
	f.issued = append(f.issued, idToken)
	_ = jsonv2.MarshalWrite(w, map[string]string{"id_token": idToken, "access_token": "provider-access-token"})
}

// signInWithIdp checks the nonce as Firebase does: the id_token must carry
// the SHA-256 of the raw nonce sent with it.
func (f *fakeIDP) signInWithIdp(w http.ResponseWriter, req *http.Request, body []byte) {
	var in struct {
		RequestURI string `json:"requestUri"`
		PostBody   string `json:"postBody"`
	}
	if err := jsonv2.Unmarshal(body, &in); err != nil {
		http.Error(w, `{"error":{"message":"INVALID_REQUEST"}}`, http.StatusBadRequest)
		return
	}
	if req.Header.Get("X-Goog-Api-Key") != testFirebaseAPIKey {
		http.Error(w, `{"error":{"message":"API_KEY_INVALID"}}`, http.StatusBadRequest)
		return
	}
	if f.idpError != "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, f.idpError)
		return
	}
	post, err := url.ParseQuery(in.PostBody)
	if err != nil {
		f.t.Errorf("postBody: %v", err)
	}
	parts := strings.Split(post.Get("id_token"), ".")
	var claims struct {
		Nonce string `json:"nonce"`
	}
	if len(parts) == 3 {
		raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = jsonv2.Unmarshal(raw, &claims)
	}
	f.rawNonce = post.Get("nonce")
	f.issued = append(f.issued, f.rawNonce)
	sum := sha256.Sum256([]byte(f.rawNonce))
	provider := post.Get("providerId")
	if (!f.laxNonce && claims.Nonce != hex.EncodeToString(sum[:])) ||
		(provider != "google.com" && provider != "apple.com") ||
		!strings.HasPrefix(in.RequestURI, testOrigin+"/signin/") {
		http.Error(w, `{"error":{"message":"MISSING_OR_INVALID_NONCE"}}`, http.StatusBadRequest)
		return
	}
	if f.needConfirmation {
		_ = jsonv2.MarshalWrite(w, map[string]any{"needConfirmation": true, "email": f.email})
		return
	}
	token := f.h.idToken(f.t, f.uid, f.email, f.verified, f.h.now.Add(time.Hour))
	f.issued = append(f.issued, token)
	_ = jsonv2.MarshalWrite(w, map[string]string{"idToken": token})
}

var hexNonce = regexp.MustCompile(`^[0-9a-f]{64}$`)

// consent is the user agreeing at the provider: it records what the
// authorization URL asked for and returns the callback's state and code.
func (f *fakeIDP) consent(t *testing.T, provider, location string) (state, code string) {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse authorize url: %v", err)
	}
	q := u.Query()
	if q.Get("state") == "" || !hexNonce.MatchString(q.Get("nonce")) {
		t.Fatalf("authorize url lacks a state or a hashed nonce: %s", location)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	code = "auth-code-" + provider + "-" + strings.Repeat("x", f.next)
	f.grants[code] = idpGrant{provider, q.Get("nonce"), q.Get("code_challenge"), q.Get("redirect_uri")}
	f.issued = append(f.issued, code)
	return q.Get("state"), code
}

// newProviderHarness is a sign-in server with Google and Apple switched on
// and pointed at fakes.
func newProviderHarness(t *testing.T) (*signInHarness, *fakeIDP) {
	t.Helper()
	h := newSignInHarness(t)
	f := &fakeIDP{t: t, h: h, grants: map[string]idpGrant{}, uid: "provider-uid", email: "sam@example.com", verified: true}
	opts := Options{BaseURL: testOrigin, FirebaseProject: "routemate-city", EmailSender: h.sender, BillingHook: &fakeBilling{}}
	opts.SignIn = testSignInConfig(t, f)
	srv := New(h.srv.store, opts)
	srv.firebaseKeys, srv.now = h.srv.firebaseKeys, h.srv.now
	h.srv = srv
	return h, f
}

func testSignInConfig(t *testing.T, f *fakeIDP) SignInConfig {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("apple key: %v", err)
	}
	f.appleKey = key
	return SignInConfig{
		FirebaseAPIKey: testFirebaseAPIKey,
		Google:         GoogleConfig{ClientID: testGoogleClientID, ClientSecret: testGoogleClientSecret},
		Apple:          AppleConfig{ServicesID: testAppleServicesID, TeamID: testAppleTeamID, KeyID: testAppleKeyID, Key: f.appleKey},
		client:         &http.Client{Transport: f},
	}
}

// startSignIn opens GET /signin/{provider} and returns where it sends the
// browser.
func startSignIn(t *testing.T, b *browser, provider, next string) string {
	t.Helper()
	rec := b.get("/signin/" + provider + "?next=" + url.QueryEscape(next))
	if rec.Code != http.StatusFound {
		t.Fatalf("start %s status = %d, want 302", provider, rec.Code)
	}
	return rec.Header().Get("Location")
}

func callbackPath(provider, state, code string) string {
	return "/signin/" + provider + "/callback?" + url.Values{"state": {state}, "code": {code}}.Encode()
}

// refusedSignIn asserts a callback left the browser signed out on the
// sign-in page with a message to act on.
func refusedSignIn(t *testing.T, b *browser, rec *httptest.ResponseRecorder, say string) {
	t.Helper()
	if rec.Code < 400 {
		t.Fatalf("status = %d (location %q), want a refusal", rec.Code, rec.Header().Get("Location"))
	}
	body := rec.Body.String()
	if !strings.Contains(body, `action="/signin/email"`) || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, say) {
		t.Fatalf("want the sign-in page saying %q, got %q", say, body)
	}
	if b.signedIn() {
		t.Fatal("refused sign-in left a session")
	}
	checkPage(t, b.srv, rec, false)
}

func TestGoogleSignIn(t *testing.T) {
	h, f := newProviderHarness(t)
	b := newBrowser(h.srv)
	next := "/apps?from=google"
	location := startSignIn(t, b, "google", next)

	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	q := u.Query()
	if u.Scheme != "https" || u.Host != "accounts.google.com" || u.Path != "/o/oauth2/v2/auth" {
		t.Fatalf("authorize endpoint = %s", location)
	}
	for key, want := range map[string]string{
		"response_type":         "code",
		"client_id":             testGoogleClientID,
		"redirect_uri":          testOrigin + "/signin/google/callback",
		"scope":                 "openid email",
		"code_challenge_method": "S256",
	} {
		if got := q.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if len(q.Get("code_challenge")) != 43 {
		t.Errorf("code_challenge = %q, want an S256 digest", q.Get("code_challenge"))
	}

	state, code := f.consent(t, "google", location)
	rec := b.get(callbackPath("google", state, code))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != next {
		t.Fatalf("callback = %d to %q, want 303 to %q (body %q)", rec.Code, rec.Header().Get("Location"), next, rec.Body.String())
	}
	if !b.signedIn() {
		t.Fatal("callback left the browser signed out")
	}
	user, err := h.srv.store.GetUserByFirebaseUID(t.Context(), "provider-uid")
	if err != nil || user.Email != "sam@example.com" {
		t.Fatalf("users row = %+v, %v", user, err)
	}
}

// TestGoogleSignInRefusals proves only the browser that started a sign-in
// can finish it, once, with the code and token issued for it.
func TestGoogleSignInRefusals(t *testing.T) {
	const expired = "expired or was already used"
	const failed = "couldn&#39;t sign you in with Google"
	type attempt struct {
		h           *signInHarness
		f           *fakeIDP
		b           *browser
		state, code string
	}
	for _, tc := range []struct {
		name string
		say  string
		do   func(t *testing.T, a attempt) (*browser, string) // returns the browser and callback to open
	}{
		{"no state", expired, func(_ *testing.T, a attempt) (*browser, string) {
			return a.b, callbackPath("google", "", a.code)
		}},
		{"wrong state", expired, func(_ *testing.T, a attempt) (*browser, string) {
			return a.b, callbackPath("google", "forged-state", a.code)
		}},
		{"another browser", expired, func(_ *testing.T, a attempt) (*browser, string) {
			return newBrowser(a.h.srv), callbackPath("google", a.state, a.code)
		}},
		{"another browser mid sign-in", expired, func(t *testing.T, a attempt) (*browser, string) {
			victim := newBrowser(a.h.srv)
			startSignIn(t, victim, "google", "")
			return victim, callbackPath("google", a.state, a.code)
		}},
		{"expired", expired, func(_ *testing.T, a attempt) (*browser, string) {
			a.h.now = a.h.now.Add(11 * time.Minute)
			return a.b, callbackPath("google", a.state, a.code)
		}},
		{"code from another attempt", failed, func(t *testing.T, a attempt) (*browser, string) {
			_, injected := a.f.consent(t, "google", startSignIn(t, newBrowser(a.h.srv), "google", ""))
			return a.b, callbackPath("google", a.state, injected)
		}},
		{"wrong nonce", failed, func(_ *testing.T, a attempt) (*browser, string) {
			// Our own check, even if Firebase were to let it through.
			a.f.nonceInToken, a.f.laxNonce = strings.Repeat("0", 64), true
			return a.b, callbackPath("google", a.state, a.code)
		}},
		{"no code", failed, func(_ *testing.T, a attempt) (*browser, string) {
			return a.b, callbackPath("google", a.state, "")
		}},
		{"cancelled", "cancelled", func(_ *testing.T, a attempt) (*browser, string) {
			return a.b, "/signin/google/callback?error=access_denied&state=" + url.QueryEscape(a.state)
		}},
		{"email already used by another method", "different sign-in method", func(_ *testing.T, a attempt) (*browser, string) {
			a.f.needConfirmation = true
			return a.b, callbackPath("google", a.state, a.code)
		}},
		{"unverified email", failed, func(_ *testing.T, a attempt) (*browser, string) {
			a.f.verified = false
			return a.b, callbackPath("google", a.state, a.code)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := newProviderHarness(t)
			b := newBrowser(h.srv)
			state, code := f.consent(t, "google", startSignIn(t, b, "google", ""))
			who, target := tc.do(t, attempt{h, f, b, state, code})
			refusedSignIn(t, who, who.get(target), tc.say)
		})
	}

	t.Run("replayed callback", func(t *testing.T) {
		h, f := newProviderHarness(t)
		b := newBrowser(h.srv)
		state, code := f.consent(t, "google", startSignIn(t, b, "google", ""))
		// Keep the cookies: the server, not the cleared cookie, must refuse.
		replay := newBrowser(h.srv)
		for name, c := range b.cookies {
			replay.cookies[name] = c
		}
		if rec := b.get(callbackPath("google", state, code)); rec.Code != http.StatusSeeOther {
			t.Fatalf("first callback = %d", rec.Code)
		}
		f.grants[code] = idpGrant{} // even a provider that took the code twice
		refusedSignIn(t, replay, replay.get(callbackPath("google", state, code)), expired)
	})

	t.Run("cross-origin next goes to the account page", func(t *testing.T) {
		for _, next := range []string{"https://evil.example.com/x", "//evil.example.com", `/\evil.example.com`} {
			h, f := newProviderHarness(t)
			b := newBrowser(h.srv)
			state, code := f.consent(t, "google", startSignIn(t, b, "google", next))
			rec := b.get(callbackPath("google", state, code) + "&next=" + url.QueryEscape(next))
			if got := rec.Header().Get("Location"); got != "/apps" {
				t.Errorf("next %q: Location = %q, want /apps", next, got)
			}
		}
	})

	t.Run("only a next of sensible length is kept", func(t *testing.T) {
		// Every start holds its next in memory until it expires.
		long := "/apps?state=" + strings.Repeat("a", 4000)
		for next, want := range map[string]string{long: long, "/apps?state=" + strings.Repeat("a", 20000): "/apps"} {
			h, f := newProviderHarness(t)
			b := newBrowser(h.srv)
			state, code := f.consent(t, "google", startSignIn(t, b, "google", next))
			rec := b.get(callbackPath("google", state, code))
			if got := rec.Header().Get("Location"); got != want {
				t.Errorf("next of %d bytes: went to one of %d bytes, want %d", len(next), len(got), len(want))
			}
		}
	})

	t.Run("a flood of starts forgets the oldest, not the newest", func(t *testing.T) {
		h, f := newProviderHarness(t)
		h.srv.idp.pending.limit = 2
		oldest, newest := newBrowser(h.srv), newBrowser(h.srv)
		oldState, oldCode := f.consent(t, "google", startSignIn(t, oldest, "google", ""))
		h.now = h.now.Add(time.Second)
		startSignIn(t, newBrowser(h.srv), "google", "")
		h.now = h.now.Add(time.Second)
		state, code := f.consent(t, "google", startSignIn(t, newest, "google", ""))
		refusedSignIn(t, oldest, oldest.get(callbackPath("google", oldState, oldCode)), expired)
		if rec := newest.get(callbackPath("google", state, code)); rec.Code != http.StatusSeeOther {
			t.Fatalf("newest callback = %d", rec.Code)
		}
	})

	t.Run("sign-ups closed", func(t *testing.T) {
		h, f := newProviderHarness(t)
		if err := h.srv.store.SetSignUpCap(t.Context(), 0); err != nil {
			t.Fatalf("cap: %v", err)
		}
		b := newBrowser(h.srv)
		state, code := f.consent(t, "google", startSignIn(t, b, "google", ""))
		rec := b.get(callbackPath("google", state, code))
		if rec.Code != http.StatusForbidden || !bytes.Contains(rec.Body.Bytes(), []byte("Sign-ups are closed")) || b.signedIn() {
			t.Fatalf("closed sign-up = %d %q", rec.Code, rec.Body.String())
		}
		checkPage(t, h.srv, rec, false)
	})
}
