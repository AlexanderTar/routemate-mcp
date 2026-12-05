package hosted

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/logging"
)

// postEmailFrom submits the sign-in form for email from one client address,
// returning the raw response. ip sets X-Forwarded-For; empty leaves the
// request's own remote address.
func postEmailFrom(t *testing.T, h *signInHarness, b *browser, email, ip string) *httptest.ResponseRecorder {
	t.Helper()
	form := formFields(t, b.get("/signin").Body.String(), "/signin/email")
	form.Set("email", email)
	req := httptest.NewRequest(http.MethodPost, testOrigin+"/signin/email", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if ip != "" {
		req.Header.Set("X-Forwarded-For", ip)
	}
	return b.do(req)
}

// sentPageOf follows a send POST to the sent page it redirects to.
func sentPageOf(t *testing.T, b *browser, posted *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if posted.Code != http.StatusSeeOther {
		t.Fatalf("send status = %d, want 303 to the sent page", posted.Code)
	}
	sent := b.get(posted.Header().Get("Location"))
	if sent.Code != http.StatusOK {
		t.Fatalf("sent page status = %d, want 200", sent.Code)
	}
	return sent
}

// TestEmailResendCooldownAnswersSamePage proves a second send to the same
// address inside the cooldown sends no new mail but answers exactly the
// page a first send would, so a refused send leaks nothing about limits.
func TestEmailResendCooldownAnswersSamePage(t *testing.T) {
	h := newSignInHarness(t)
	b := newBrowser(h.srv)
	first := sentPageOf(t, b, postEmailFrom(t, h, b, "sam@example.com", ""))
	if len(h.sender.to) != 1 {
		t.Fatalf("first send mailed %d times, want one", len(h.sender.to))
	}
	second := sentPageOf(t, b, postEmailFrom(t, h, b, "sam@example.com", ""))
	if len(h.sender.to) != 1 {
		t.Fatalf("resend mailed again: %d mails, want still one", len(h.sender.to))
	}
	if second.Body.String() != first.Body.String() {
		t.Fatal("resend page differs from the first send's page: a refused send must answer the same page")
	}
}

// TestEmailPerIPCapAnswersSamePage proves one client cannot loop over
// distinct addresses: past the per-client cap no more mail goes out, and
// every answer stays the same page.
func TestEmailPerIPCapAnswersSamePage(t *testing.T) {
	h := newSignInHarness(t)
	b := newBrowser(h.srv)
	const attempts = 15
	var refusedBody, refusedEmail string
	for i := 0; i < attempts; i++ {
		email := fmt.Sprintf("user%02d@example.com", i)
		sent := sentPageOf(t, b, postEmailFrom(t, h, b, email, "203.0.113.7"))
		if len(h.sender.to) == i {
			refusedBody, refusedEmail = sent.Body.String(), email
		}
	}
	if len(h.sender.to) >= attempts {
		t.Fatalf("one client sent %d mails for %d addresses, want a per-client cap to stop it", len(h.sender.to), attempts)
	}
	if refusedBody == "" {
		t.Fatal("no send was refused, want the per-client cap to bite within 15 attempts")
	}
	// The refused send must be indistinguishable from a real one: the
	// same address from a fresh client address goes out, on the same
	// page.
	before := len(h.sender.to)
	again := sentPageOf(t, b, postEmailFrom(t, h, b, refusedEmail, "203.0.113.8"))
	if len(h.sender.to) != before+1 {
		t.Fatalf("retry mailed %d times, want one more", len(h.sender.to)-before)
	}
	if again.Body.String() != refusedBody {
		t.Fatal("refused send's page differs from the retry's page: a refused send must answer the same page")
	}
}

// postEmailSpoofed submits the sign-in form for email from one real client
// that rotates a forged X-Forwarded-For each time. realIP is the address
// the edge proxy reports (X-Real-IP); spoof is the client-controlled
// X-Forwarded-For value on that request.
func postEmailSpoofed(t *testing.T, h *signInHarness, b *browser, email, realIP, spoof string) *httptest.ResponseRecorder {
	t.Helper()
	form := formFields(t, b.get("/signin").Body.String(), "/signin/email")
	form.Set("email", email)
	req := httptest.NewRequest(http.MethodPost, testOrigin+"/signin/email", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Real-IP", realIP)
	req.Header.Set("X-Forwarded-For", spoof)
	return b.do(req)
}

// TestEmailPerIPCapSurvivesSpoofedForwardedFor proves one client cannot
// dodge the per-client cap by rotating a forged X-Forwarded-For: the cap
// follows the address the edge proxy reports, so the loop still stops and
// every answer stays the same page.
func TestEmailPerIPCapSurvivesSpoofedForwardedFor(t *testing.T) {
	h := newSignInHarness(t)
	b := newBrowser(h.srv)
	const attempts = 15
	var refused bool
	for i := 0; i < attempts; i++ {
		email := fmt.Sprintf("spoof%02d@example.com", i)
		rec := postEmailSpoofed(t, h, b, email, "203.0.113.7", fmt.Sprintf("10.9.8.%d", i+1))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("send %d status = %d, want 303 to the sent page", i, rec.Code)
		}
		if len(h.sender.to) == i {
			refused = true
		}
	}
	if len(h.sender.to) >= attempts {
		t.Fatalf("one client sent %d mails for %d addresses while rotating X-Forwarded-For, want the per-client cap to stop it", len(h.sender.to), attempts)
	}
	if !refused {
		t.Fatal("no send was refused, want the per-client cap to bite within 15 attempts despite rotated X-Forwarded-For")
	}
}

// postEmailForwarded submits the sign-in form for email with a full
// X-Forwarded-For chain and no X-Real-IP. Proxies append after what they
// receive, so the last hop is the entry the client controls least, and
// the one the per-client cap bills.
func postEmailForwarded(t *testing.T, h *signInHarness, b *browser, email, fwd string) *httptest.ResponseRecorder {
	t.Helper()
	form := formFields(t, b.get("/signin").Body.String(), "/signin/email")
	form.Set("email", email)
	req := httptest.NewRequest(http.MethodPost, testOrigin+"/signin/email", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-For", fwd)
	return b.do(req)
}

// TestEmailPerIPCapUsesLastForwardedHop proves the per-client cap follows
// the last X-Forwarded-For hop when X-Real-IP is absent: one client
// rotating forged first entries behind a stable last hop is still capped,
// and every answer stays the same page.
func TestEmailPerIPCapUsesLastForwardedHop(t *testing.T) {
	h := newSignInHarness(t)
	b := newBrowser(h.srv)
	const attempts = 15
	var refused bool
	for i := 0; i < attempts; i++ {
		email := fmt.Sprintf("hop%02d@example.com", i)
		rec := postEmailForwarded(t, h, b, email, fmt.Sprintf("10.9.8.%d, 203.0.113.7", i+1))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("send %d status = %d, want 303 to the sent page", i, rec.Code)
		}
		if len(h.sender.to) == i {
			refused = true
		}
	}
	if len(h.sender.to) >= attempts {
		t.Fatalf("one client sent %d mails for %d addresses while rotating the first X-Forwarded-For entry, want the per-client cap to stop it", len(h.sender.to), attempts)
	}
	if !refused {
		t.Fatal("no send was refused, want the per-client cap to bite within 15 attempts on the last X-Forwarded-For hop")
	}
}

// TestEmailGlobalCapAnswersSamePage proves a loop spread over client
// addresses still stops at the global per-minute cap, answering the same
// page throughout.
func TestEmailGlobalCapAnswersSamePage(t *testing.T) {
	h := newSignInHarness(t)
	b := newBrowser(h.srv)
	const attempts = 40
	var refusedBody, refusedEmail string
	for i := 0; i < attempts; i++ {
		email := fmt.Sprintf("bulk%02d@example.com", i)
		sent := sentPageOf(t, b, postEmailFrom(t, h, b, email, fmt.Sprintf("198.51.100.%d", i+1)))
		if len(h.sender.to) == i {
			refusedBody, refusedEmail = sent.Body.String(), email
		}
	}
	if len(h.sender.to) >= attempts {
		t.Fatalf("sent %d mails for %d addresses, want a global cap to stop it", len(h.sender.to), attempts)
	}
	if refusedBody == "" {
		t.Fatal("no send was refused, want the global cap to bite within 40 attempts")
	}
	// The refused send must be indistinguishable from a real one: once
	// the minute passes the same address goes out, on the same page.
	h.now = h.now.Add(time.Minute + time.Second)
	before := len(h.sender.to)
	again := sentPageOf(t, b, postEmailFrom(t, h, b, refusedEmail, "198.51.100.250"))
	if len(h.sender.to) != before+1 {
		t.Fatalf("retry mailed %d times, want one more", len(h.sender.to)-before)
	}
	if again.Body.String() != refusedBody {
		t.Fatal("refused send's page differs from the retry's page: a refused send must answer the same page")
	}
}

// TestEmailExpiredLinksPruned proves a new send attempt clears out expired
// link rows instead of letting them pile up.
func TestEmailExpiredLinksPruned(t *testing.T) {
	h := newSignInHarness(t)
	b := newBrowser(h.srv)
	if rec := postEmailFrom(t, h, b, "old@example.com", ""); rec.Code != http.StatusSeeOther {
		t.Fatalf("first send status = %d, want 303", rec.Code)
	}
	token := tokenFromLink(t, h.sender.link[0])
	h.now = h.now.Add(EmailLinkLifetime + time.Hour)
	if rec := postEmailFrom(t, h, b, "new@example.com", ""); rec.Code != http.StatusSeeOther {
		t.Fatalf("later send status = %d, want 303", rec.Code)
	}
	if _, err := h.srv.store.GetEmailLink(t.Context(), hashSecret(token)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired link row survives a later send: err = %v, want it pruned", err)
	}
}

// TestEmailSendFailureLogsStatusNotAddress proves a failed send is logged
// with the delivery status but never the address it was meant for.
func TestEmailSendFailureLogsStatusNotAddress(t *testing.T) {
	h := newSignInHarness(t)
	h.sender.err = errors.New("hosted: resend: status 502")
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(logging.New(&buf))
	t.Cleanup(func() { slog.SetDefault(previous) })
	b := newBrowser(h.srv)
	if rec := postEmailFrom(t, h, b, "sam@example.com", ""); rec.Code != http.StatusBadGateway {
		t.Fatalf("failed send status = %d, want 502", rec.Code)
	}
	logged := buf.String()
	if !strings.Contains(logged, "502") {
		t.Fatalf("failure log lacks the delivery status: %q", logged)
	}
	if strings.Contains(logged, "sam@example.com") || strings.Contains(logged, "sam@") {
		t.Fatalf("failure log names the address: %q", logged)
	}
}
