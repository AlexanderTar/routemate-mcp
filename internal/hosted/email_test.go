package hosted

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"
)

// fakeSender records sign-in links instead of sending mail. Setting err
// makes every send fail with it, for the delivery-failure path.
type fakeSender struct {
	to   []string
	link []string
	err  error
}

func (f *fakeSender) SendSignInLink(_ context.Context, email, link string) error {
	if f.err != nil {
		return f.err
	}
	f.to = append(f.to, email)
	f.link = append(f.link, link)
	return nil
}

// tokenFromLink extracts the raw token from a sign-in link.
func tokenFromLink(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse link: %v", err)
	}
	token := u.Query().Get("token")
	if token == "" {
		t.Fatalf("link lacks token: %q", link)
	}
	return token
}

// Unit 2 red: email sign-in links go out through the sender, complete
// sign-in exactly once, and reused or expired links are refused.
func TestEmailLinkSignIn(t *testing.T) {
	srv, _, _ := newTestServer(t)
	fixed := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	srv.store.now = func() time.Time { return fixed }
	srv.now = func() time.Time { return fixed }
	sender := &fakeSender{}
	srv.emailSender = sender

	link, err := srv.RequestEmailLink(t.Context(), "linkuser@example.com")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if len(sender.to) != 1 || sender.to[0] != "linkuser@example.com" {
		t.Fatalf("link not sent to user: %+v", sender.to)
	}

	token := tokenFromLink(t, link)
	user, err := srv.CompleteEmailLink(t.Context(), token)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if user.Email != "linkuser@example.com" {
		t.Fatalf("wrong user: %+v", user)
	}

	t.Run("reused link refused", func(t *testing.T) {
		if _, err := srv.CompleteEmailLink(t.Context(), token); err == nil {
			t.Fatal("reused link accepted")
		}
	})

	t.Run("expired link refused", func(t *testing.T) {
		past := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
		srv.store.now = func() time.Time { return past }
		srv.now = func() time.Time { return past }
		oldLink, err := srv.RequestEmailLink(t.Context(), "olduser@example.com")
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		srv.store.now = func() time.Time { return past.Add(2 * time.Hour) }
		srv.now = func() time.Time { return past.Add(2 * time.Hour) }
		if _, err := srv.CompleteEmailLink(t.Context(), tokenFromLink(t, oldLink)); err == nil {
			t.Fatal("expired link accepted")
		}
	})

	t.Run("link just past one hour refused", func(t *testing.T) {
		past := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
		srv.store.now = func() time.Time { return past }
		srv.now = func() time.Time { return past }
		link, err := srv.RequestEmailLink(t.Context(), "houruser@example.com")
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		srv.store.now = func() time.Time { return past.Add(EmailLinkLifetime + time.Minute) }
		srv.now = func() time.Time { return past.Add(EmailLinkLifetime + time.Minute) }
		if _, err := srv.CompleteEmailLink(t.Context(), tokenFromLink(t, link)); err == nil {
			t.Fatal("link past one hour accepted")
		}
	})

	t.Run("link just inside one hour completes", func(t *testing.T) {
		past := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
		srv.store.now = func() time.Time { return past }
		srv.now = func() time.Time { return past }
		link, err := srv.RequestEmailLink(t.Context(), "freshuser@example.com")
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		srv.store.now = func() time.Time { return past.Add(EmailLinkLifetime - time.Minute) }
		srv.now = func() time.Time { return past.Add(EmailLinkLifetime - time.Minute) }
		if _, err := srv.CompleteEmailLink(t.Context(), tokenFromLink(t, link)); err != nil {
			t.Fatalf("link inside one hour refused: %v", err)
		}
	})

	t.Run("resend default client has a timeout", func(t *testing.T) {
		sender := &ResendSender{APIKey: "test-key", From: "test@example.com"}
		if got := sender.client().Timeout; got <= 0 {
			t.Fatalf("default resend client timeout = %v, want positive", got)
		}
	})
}

// Unit 2 red: the design refuses an address without a dotted domain, so no
// link goes out for one.
func TestRequestEmailLinkRefusesBareDomain(t *testing.T) {
	for _, email := range []string{
		"sam@example",
		"SAM@EXAMPLE",
		"a@b",
		"user@localhost",
	} {
		t.Run(email, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			sender := &fakeSender{}
			srv.emailSender = sender
			if _, err := srv.RequestEmailLink(t.Context(), email); !errors.Is(err, errInvalidEmail) {
				t.Fatalf("RequestEmailLink(%q) = %v, want %v", email, err, errInvalidEmail)
			}
			if len(sender.link) != 0 {
				t.Fatalf("a link went out for %q", email)
			}
		})
	}
}
