package hosted

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// fakeBilling records subscription cancellations.
type fakeBilling struct {
	cancelled []string
}

func (f *fakeBilling) CancelSubscription(_ context.Context, userID string) error {
	f.cancelled = append(f.cancelled, userID)
	return nil
}

// Unit 5 red: deleting the account removes the user's grants, tokens,
// keys and row, and calls the billing hook to cancel the subscription.
func TestAccountDeletion(t *testing.T) {
	srv, user, client := newTestServer(t)
	fixed := time.Now().UTC().Truncate(time.Millisecond)
	srv.store.now = func() time.Time { return fixed }
	srv.now = func() time.Time { return fixed }
	billing := &fakeBilling{}
	srv.billingHook = billing

	_, pair := postForm(t, srv, "/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issueCode(t, srv, user, client)},
		"redirect_uri":  {"https://app.example.com/callback"},
		"client_id":     {client.ID},
		"code_verifier": {testVerifier},
	})
	accessHash := hashSecret(pair.AccessToken)
	if _, err := srv.store.CreateAPIKey(t.Context(), APIKey{
		KeyHash: hashSecret("raw-key-1"),
		UserID:  user.ID,
		Name:    "test key",
	}); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	if err := srv.store.SetStripeCustomer(t.Context(), user.ID, "cus_test123"); err != nil {
		t.Fatalf("set stripe customer: %v", err)
	}
	signin := httptest.NewRequest(http.MethodGet, "https://auth.example.com/signin", nil)
	if err := srv.StartSession(httptest.NewRecorder(), signin, user.ID); err != nil {
		t.Fatalf("start session: %v", err)
	}
	sessID, _, err := srv.mintSession(t.Context(), user.ID)
	if err != nil {
		t.Fatalf("mint session: %v", err)
	}
	sessHash := hashSecret(sessID)
	const emailToken = "rm_el_delete-probe"
	if err := srv.store.CreateEmailLink(t.Context(), EmailLink{
		TokenHash: hashSecret(emailToken),
		Email:     user.Email,
		ExpiresAt: fixed.Add(time.Hour),
	}); err != nil {
		t.Fatalf("create email link: %v", err)
	}

	if err := srv.DeleteAccount(t.Context(), user.ID); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	if len(billing.cancelled) != 1 || billing.cancelled[0] != user.ID {
		t.Fatalf("billing hook calls = %+v, want one for the user", billing.cancelled)
	}
	for name, check := range map[string]error{
		"user":    mustBeGone(t, func() error { _, err := srv.store.GetUser(t.Context(), user.ID); return err }),
		"token":   mustBeGone(t, func() error { _, err := srv.store.GetToken(t.Context(), accessHash); return err }),
		"apikey":  mustBeGone(t, func() error { _, err := srv.store.GetAPIKey(t.Context(), hashSecret("raw-key-1")); return err }),
		"stripe":  mustBeGone(t, func() error { _, err := srv.store.GetStripeCustomer(t.Context(), user.ID); return err }),
		"session": mustBeGone(t, func() error { _, err := srv.store.GetSession(t.Context(), sessHash); return err }),
		"email":   mustBeGone(t, func() error { _, err := srv.store.GetEmailLink(t.Context(), hashSecret(emailToken)); return err }),
	} {
		if check != nil {
			t.Fatalf("%s survives deletion: %v", name, check)
		}
	}
	if grants, err := srv.ListGrants(t.Context(), user.ID); err != nil || len(grants) != 0 {
		t.Fatalf("grants survive deletion: %+v, err=%v", grants, err)
	}

	t.Run("delete over HTTP needs this session's CSRF", func(t *testing.T) {
		victim, err := srv.store.CreateUser(t.Context(), "deletevictim@example.com")
		if err != nil {
			t.Fatalf("create victim: %v", err)
		}
		other, err := srv.store.CreateUser(t.Context(), "deleteother@example.com")
		if err != nil {
			t.Fatalf("create other user: %v", err)
		}
		cookie := signInThroughSession(t, srv, victim)
		for name, token := range map[string]string{
			"missing": "",
			"wrong":   "rm_csrf_forged",
			"foreign": consentToken(t, srv, client, signInThroughSession(t, srv, other)),
			"earlier": consentToken(t, srv, client, signInThroughSession(t, srv, victim)),
		} {
			t.Run(name, func(t *testing.T) {
				rec := postWithCookie(srv, "/account/delete", url.Values{"csrf_token": {token}}, cookie)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403", rec.Code)
				}
				if _, err := srv.store.GetUser(t.Context(), victim.ID); err != nil {
					t.Fatalf("refused delete removed the account: %v", err)
				}
			})
		}
	})
}

// mustBeGone runs a lookup that must fail with ErrNotFound. A surviving
// row (a nil error) fails the check: anything else would let deletion
// silently keep user data.
func mustBeGone(t *testing.T, lookup func() error) error {
	t.Helper()
	err := lookup()
	if err == nil {
		return errors.New("hosted: row still present")
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}
