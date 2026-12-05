package hosted

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// With a provider off, the sign-in page has no link to it: the button is
// hidden, not linked to a route that is not served. The provider that is
// on still shows.
func TestSignInHidesUnconfiguredProvider(t *testing.T) {
	for _, c := range []struct {
		name    string
		off, on string
		without func(*SignInConfig)
	}{
		{name: "apple off", off: "apple", on: "google", without: func(c *SignInConfig) { c.Apple = AppleConfig{} }},
		{name: "google off", off: "google", on: "apple", without: func(c *SignInConfig) { c.Google = GoogleConfig{} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, f := newProviderHarness(t)
			cfg := testSignInConfig(t, f)
			c.without(&cfg)
			srv := New(h.srv.store, Options{BaseURL: testOrigin, FirebaseProject: "routemate-city",
				EmailSender: h.sender, BillingHook: &fakeBilling{}, SignIn: cfg})
			srv.firebaseKeys, srv.now = h.srv.firebaseKeys, h.srv.now
			h.srv = srv
			b := newBrowser(h.srv)
			rec := b.get("/signin?next=%2Faccount")
			if rec.Code != http.StatusOK {
				t.Fatalf("sign-in page status = %d, want 200", rec.Code)
			}
			// DOM parse: no anchor targets the missing provider's start route.
			on := false
			for _, a := range parseDOM(t, rec).tags("a") {
				for _, attr := range a.Attr {
					if attr.Key != "href" {
						continue
					}
					if strings.HasPrefix(attr.Val, "/signin/"+c.off) {
						t.Fatalf("sign-in page links to %s while it is off: %q", c.off, attr.Val)
					}
					if strings.HasPrefix(attr.Val, "/signin/"+c.on) {
						on = true
					}
				}
			}
			if !on {
				t.Fatalf("sign-in page hides %s too, want the configured provider to show", c.on)
			}
		})
	}
}

// resendDisabled reports whether the sent page's resend form cannot be
// submitted: its button carries the disabled attribute.
func resendDisabled(t *testing.T, rec *httptest.ResponseRecorder) bool {
	t.Helper()
	form := parseDOM(t, rec).form("/signin/email")
	if form == nil {
		t.Fatal("sent page has no resend form")
	}
	for n := range form.Descendants() {
		if n.Type == html.ElementNode && (n.Data == "button" || n.Data == "input") {
			for _, a := range n.Attr {
				if a.Key == "disabled" {
					return true
				}
			}
		}
	}
	return false
}

// refreshPath reads the meta refresh target from a sent page, the URL the
// browser reloads to re-enable the resend control without JavaScript.
func refreshPath(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	got := refresh(parseDOM(t, rec))
	if got == "" {
		t.Fatal("sent page has no refresh, want it to re-enable the resend control without JavaScript")
	}
	_, after, _ := strings.Cut(got, "url=")
	if after == "" {
		t.Fatalf("refresh %q has no url, want the follow-up sent page", got)
	}
	return after
}

// The sent page answers a POST with a redirect to a GET page, so reloading
// never re-sends. The resend control is disabled during the cooldown, and
// the page is identical for limited and real sends; past the cooldown the
// control is enabled and resends.
func TestSentPageDisablesResendDuringCooldown(t *testing.T) {
	h := newSignInHarness(t)
	b := newBrowser(h.srv)
	form := formFields(t, b.get("/signin").Body.String(), "/signin/email")
	form.Set("email", "sam@example.com")
	first := b.post("/signin/email", form)
	if first.Code != http.StatusSeeOther {
		t.Fatalf("first send status = %d, want 303 to the sent page", first.Code)
	}
	sentURL := first.Header().Get("Location")
	if !strings.HasPrefix(sentURL, "/signin/sent") {
		t.Fatalf("first send redirects to %q, want the sent page", sentURL)
	}
	sent := b.get(sentURL)
	if sent.Code != http.StatusOK {
		t.Fatalf("sent page status = %d, want 200", sent.Code)
	}
	if !resendDisabled(t, sent) {
		t.Fatal("sent page resend control is enabled inside the cooldown, want it disabled")
	}
	// The refreshed follow-up page stays disabled during the cooldown.
	follow := b.get(refreshPath(t, sent))
	if follow.Code != http.StatusOK {
		t.Fatalf("follow-up page status = %d, want 200", follow.Code)
	}
	if !resendDisabled(t, follow) {
		t.Fatal("follow-up page resend control is enabled inside the cooldown, want it disabled")
	}
	// A limited resend answers the same page as a real send, on both the
	// redirect target and the refreshed follow-up.
	again := formFields(t, sent.Body.String(), "/signin/email")
	second := b.post("/signin/email", again)
	if second.Code != http.StatusSeeOther || second.Header().Get("Location") != sentURL {
		t.Fatalf("limited resend = %d to %q, want 303 to %q like the real send",
			second.Code, second.Header().Get("Location"), sentURL)
	}
	if got := b.get(second.Header().Get("Location")).Body.String(); got != sent.Body.String() {
		t.Fatal("limited send page differs from the real send page")
	}
	if got := b.get(refreshPath(t, b.get(second.Header().Get("Location")))).Body.String(); got != follow.Body.String() {
		t.Fatal("limited send follow-up differs from the real send follow-up")
	}
	// Past the cooldown the control is enabled and resends.
	h.now = h.now.Add(emailResendCooldown + time.Second)
	ready := b.get(refreshPath(t, sent))
	if ready.Code != http.StatusOK {
		t.Fatalf("sent page past the cooldown status = %d, want 200", ready.Code)
	}
	if resendDisabled(t, ready) {
		t.Fatal("sent page resend control is still disabled past the cooldown, want it enabled")
	}
	mails := len(h.sender.to)
	if rec := b.post("/signin/email", formFields(t, ready.Body.String(), "/signin/email")); rec.Code != http.StatusSeeOther {
		t.Fatalf("resend past the cooldown status = %d, want 303", rec.Code)
	}
	if len(h.sender.to) != mails+1 {
		t.Fatal("resend past the cooldown sent nothing, want a new mail")
	}
}

// The follow-up page never reads the store: its resend state comes only
// from this browser's own saved send time, so it cannot reveal whether an
// address was mailed or a cap was hit.
func TestSentPageCooldownUsesBrowserCookieNotStore(t *testing.T) {
	h := newSignInHarness(t)
	victim := newBrowser(h.srv)
	if rec := postEmailFrom(t, h, victim, "victim@example.com", ""); rec.Code != http.StatusSeeOther {
		t.Fatalf("victim send status = %d, want 303", rec.Code)
	}
	probes := func(email string, at time.Time) *httptest.ResponseRecorder {
		probe := newBrowser(h.srv)
		probe.cookies[emailCookieName] = &http.Cookie{Name: emailCookieName,
			Value: url.Values{"email": {email}, "next": {"/account"},
				"at": {strconv.FormatInt(at.Unix(), 10)}}.Encode()}
		return probe.get("/signin/sent?next=%2Faccount")
	}
	old := h.now.Add(-2 * emailResendCooldown)
	for _, email := range []string{"victim@example.com", "nobody@example.com"} {
		if rec := probes(email, old); resendDisabled(t, rec) {
			t.Fatalf("%s with an old cookie shows resend disabled, want enabled: the page must not read the store", email)
		}
	}
	for _, email := range []string{"victim@example.com", "nobody@example.com"} {
		if rec := probes(email, h.now); !resendDisabled(t, rec) {
			t.Fatalf("%s with a fresh cookie shows resend enabled, want disabled", email)
		}
	}
}

// A send refused by the per-client cap shows the same disabled follow-up
// as a real send, so the limit stays hidden past the redirect too.
func TestSentPageIPCapFollowUpStaysDisabled(t *testing.T) {
	h := newSignInHarness(t)
	b := newBrowser(h.srv)
	const attempts = 15
	var refused string
	for i := 0; i < attempts; i++ {
		email := fmt.Sprintf("capped%02d@example.com", i)
		if rec := postEmailFrom(t, h, b, email, "203.0.113.7"); rec.Code != http.StatusSeeOther {
			t.Fatalf("send %d status = %d, want 303", i, rec.Code)
		}
		if len(h.sender.to) == i && refused == "" {
			refused = email
		}
	}
	if refused == "" {
		t.Fatal("no send was refused, want the per-client cap to bite within 15 attempts")
	}
	follow := b.get("/signin/sent?next=%2Fapps")
	if follow.Code != http.StatusOK {
		t.Fatalf("refused follow-up status = %d, want 200", follow.Code)
	}
	if !resendDisabled(t, follow) {
		t.Fatalf("refused %s follow-up shows resend enabled, want disabled like a real send", refused)
	}
	if refresh(parseDOM(t, follow)) == "" {
		t.Fatal("refused follow-up has no refresh, want it to re-enable without JavaScript")
	}
}
