package hosted

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	testAppleServicesID = "city.routemate.mcp"
	testAppleTeamID     = "TESTTEAM01"
	testAppleKeyID      = "TESTKEY001"
)

// appleSecretValid checks the client secret as Apple does: an ES256 JWT by
// the registered key, naming the team, the Services ID and Apple, and short
// lived.
func (f *fakeIDP) appleSecretValid(secret string) bool {
	parts := strings.Split(secret, ".")
	if len(parts) != 3 {
		f.t.Errorf("client secret has %d parts", len(parts))
		return false
	}
	decode := func(part string, into any) {
		raw, err := base64.RawURLEncoding.DecodeString(part)
		if err == nil {
			err = jsonv2.Unmarshal(raw, into)
		}
		if err != nil {
			f.t.Errorf("client secret segment: %v", err)
		}
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	var claims struct {
		Iss string `json:"iss"`
		Sub string `json:"sub"`
		Aud string `json:"aud"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	decode(parts[0], &header)
	decode(parts[1], &claims)
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signed := err == nil && len(sig) == 64 && ecdsa.Verify(&f.appleKey.PublicKey, sum[:],
		new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
	now := f.h.now.Unix()
	lifetime := time.Duration(claims.Exp-claims.Iat) * time.Second
	switch {
	case !signed:
		f.t.Errorf("client secret signature does not verify")
	case header.Alg != "ES256" || header.Kid != testAppleKeyID:
		f.t.Errorf("client secret header = %+v", header)
	case claims.Iss != testAppleTeamID || claims.Sub != testAppleServicesID || claims.Aud != "https://appleid.apple.com":
		f.t.Errorf("client secret claims = %+v", claims)
	case claims.Iat > now || claims.Iat < now-60 || claims.Exp <= now || lifetime > 10*time.Minute:
		f.t.Errorf("client secret lifetime: iat %d exp %d now %d", claims.Iat, claims.Exp, now)
	default:
		return true
	}
	return false
}

// crossSitePost is Apple's form_post: another site posts the form, so the
// browser sends only its SameSite=None cookies.
func (b *browser) crossSitePost(target string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, absolute(target), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://appleid.apple.com")
	sent := newBrowser(b.srv)
	for name, c := range b.cookies {
		if c.SameSite == http.SameSiteNoneMode {
			sent.cookies[name] = c
		}
	}
	rec := sent.do(req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
			continue
		}
		b.cookies[c.Name] = c
	}
	return rec
}

const appleCallback = "/signin/apple/callback"

func appleForm(state, code string) url.Values {
	return url.Values{"state": {state}, "code": {code}}
}

func TestAppleSignIn(t *testing.T) {
	h, f := newProviderHarness(t)
	f.email = "relay@privaterelay.appleid.com"
	b := newBrowser(h.srv)
	next := "/apps?from=apple"
	location := startSignIn(t, b, "apple", next)

	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	q := u.Query()
	if u.Scheme != "https" || u.Host != "appleid.apple.com" || u.Path != "/auth/authorize" {
		t.Fatalf("authorize endpoint = %s", location)
	}
	for key, want := range map[string]string{
		"response_type": "code",
		"response_mode": "form_post",
		"scope":         "name email",
		"client_id":     testAppleServicesID,
		"redirect_uri":  testOrigin + appleCallback,
	} {
		if got := q.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	// Apple wants the space as %20.
	if !strings.Contains(u.RawQuery, "scope=name%20email") {
		t.Errorf("query = %q", u.RawQuery)
	}

	state, code := f.consent(t, "apple", location)
	rec := b.crossSitePost(appleCallback, appleForm(state, code))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != next {
		t.Fatalf("callback = %d to %q, want 303 to %q (body %q)", rec.Code, rec.Header().Get("Location"), next, rec.Body.String())
	}
	if !b.signedIn() {
		t.Fatal("callback left the browser signed out")
	}
	if f.rawNonce == "" || strings.Contains(location, f.rawNonce) {
		t.Fatalf("Apple saw the raw nonce, or Firebase got none: %q", f.rawNonce)
	}
	user, err := h.srv.store.GetUserByFirebaseUID(t.Context(), "provider-uid")
	if err != nil || user.Email != "relay@privaterelay.appleid.com" {
		t.Fatalf("users row = %+v, %v", user, err)
	}
}

// TestAppleSignInRefusals proves a cross-site POST signs in only the browser
// that started, with its own state, once.
func TestAppleSignInRefusals(t *testing.T) {
	const expired = "expired or was already used"
	const failed = "couldn&#39;t sign you in with Apple"
	start := func(t *testing.T) (*fakeIDP, *browser, string, string) {
		t.Helper()
		h, f := newProviderHarness(t)
		b := newBrowser(h.srv)
		state, code := f.consent(t, "apple", startSignIn(t, b, "apple", ""))
		return f, b, state, code
	}

	t.Run("another browser", func(t *testing.T) {
		f, _, state, code := start(t)
		other := newBrowser(f.h.srv)
		refusedSignIn(t, other, other.crossSitePost(appleCallback, appleForm(state, code)), expired)
	})
	t.Run("an attacker's state posted into a victim mid sign-in", func(t *testing.T) {
		f, _, state, code := start(t)
		victim := newBrowser(f.h.srv)
		startSignIn(t, victim, "apple", "")
		refusedSignIn(t, victim, victim.crossSitePost(appleCallback, appleForm(state, code)), expired)
	})
	t.Run("no or forged state", func(t *testing.T) {
		_, b, _, code := start(t)
		for _, state := range []string{"", "forged-state"} {
			refusedSignIn(t, b, b.crossSitePost(appleCallback, appleForm(state, code)), expired)
		}
	})
	t.Run("state and code only in the query", func(t *testing.T) {
		_, b, state, code := start(t)
		refusedSignIn(t, b, b.crossSitePost(callbackPath("apple", state, code), url.Values{}), expired)
	})
	t.Run("a GET callback", func(t *testing.T) {
		_, b, state, code := start(t)
		if rec := b.get(callbackPath("apple", state, code)); rec.Code != http.StatusMethodNotAllowed || b.signedIn() {
			t.Fatalf("GET callback = %d, signed in %v", rec.Code, b.signedIn())
		}
	})
	t.Run("replayed", func(t *testing.T) {
		f, b, state, code := start(t)
		replay := newBrowser(f.h.srv)
		for name, c := range b.cookies {
			replay.cookies[name] = c
		}
		if rec := b.crossSitePost(appleCallback, appleForm(state, code)); rec.Code != http.StatusSeeOther {
			t.Fatalf("first callback = %d", rec.Code)
		}
		refusedSignIn(t, replay, replay.crossSitePost(appleCallback, appleForm(state, code)), expired)
	})
	t.Run("wrong nonce", func(t *testing.T) {
		f, b, state, code := start(t)
		f.nonceInToken, f.laxNonce = strings.Repeat("0", 64), true
		refusedSignIn(t, b, b.crossSitePost(appleCallback, appleForm(state, code)), failed)
	})
	t.Run("cancelled", func(t *testing.T) {
		_, b, state, _ := start(t)
		rec := b.crossSitePost(appleCallback, url.Values{"state": {state}, "error": {"user_cancelled_authorize"}})
		refusedSignIn(t, b, rec, "cancelled")
	})
	t.Run("an oversized form", func(t *testing.T) {
		_, b, state, code := start(t)
		form := appleForm(state, code)
		form.Set("user", strings.Repeat("a", 1<<20))
		refusedSignIn(t, b, b.crossSitePost(appleCallback, form), expired)
	})
	t.Run("cross-origin next", func(t *testing.T) {
		h, f := newProviderHarness(t)
		b := newBrowser(h.srv)
		state, code := f.consent(t, "apple", startSignIn(t, b, "apple", "https://evil.example.com/x"))
		form := appleForm(state, code)
		form.Set("next", "https://evil.example.com/x")
		if got := b.crossSitePost(appleCallback, form).Header().Get("Location"); got != "/apps" {
			t.Fatalf("Location = %q, want /apps", got)
		}
	})
}
