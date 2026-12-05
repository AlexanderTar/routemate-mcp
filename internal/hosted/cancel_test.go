package hosted

import (
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// Deleting an account ends everything that could bill it: every subscription
// of its Stripe customer, recorded here or not, and any Checkout still open.
// It does so while the account still exists.
func TestAccountDeletionCancelsSubscriptions(t *testing.T) {
	srv, fake := billingServer(t)
	b := newPayer(t, srv, "leaving@example.com")
	b.plan(t, "cus_mine", "sub_current", "active")
	fake.setSubscription("sub_current", "cus_mine", "active", "active")
	fake.setSubscription("sub_unrecorded", "cus_mine", "active", "past_due")
	fake.setSubscription("sub_ended", "cus_mine", "canceled", "canceled")
	fake.setSubscription("sub_neighbour", "cus_other", "active", "active")
	fake.setSession("cs_test_open", "cus_mine", b.user.ID, "")
	cancels := 0
	fake.onCancel = func() {
		cancels++
		if _, err := srv.store.GetStripeCustomer(t.Context(), b.user.ID); err != nil {
			t.Errorf("cancelled after the account's rows were removed: %v", err)
		}
	}

	if rec := b.post("/account/delete", url.Values{"confirm": {"delete"}}); rec.Code != http.StatusFound {
		t.Fatalf("delete = %d", rec.Code)
	}
	for id, want := range map[string]string{
		"sub_current": "canceled", "sub_unrecorded": "canceled", "sub_neighbour": "active",
	} {
		if got := fake.status(id); got != want {
			t.Errorf("%s is %s, want %s", id, got, want)
		}
	}
	if cancels != 2 {
		t.Errorf("cancellations = %d, want the two live ones", cancels)
	}
	if got := fake.sessionStatus("cs_test_open"); got != "expired" {
		t.Errorf("open Checkout is %s, want expired so it can't be paid later", got)
	}
	if _, err := srv.store.GetUser(t.Context(), b.user.ID); err == nil {
		t.Error("the account is still there")
	}
}

// If Stripe can't be told to stop billing, nothing is deleted and the person
// is told so. Once Stripe answers, the same request works.
func TestAccountDeletionStopsWhenStripeFails(t *testing.T) {
	srv, fake := billingServer(t)
	b := newPayer(t, srv, "leaving@example.com")
	b.plan(t, "cus_mine", "sub_mine", "active")
	fake.setSubscription("sub_mine", "cus_mine", "active", "active")
	fake.setDown(true)

	rec := b.post("/account/delete", url.Values{"confirm": {"delete"}})
	if body := rec.Body.String(); rec.Code != http.StatusBadGateway || !strings.Contains(body, `href="/account"`) {
		t.Fatalf("delete with Stripe down = %d %s, want a 502 page leading back to the account", rec.Code, body)
	}
	if _, err := srv.store.GetUser(t.Context(), b.user.ID); err != nil {
		t.Fatalf("the account was deleted while still billed: %v", err)
	}
	if rec := b.get("/account"); rec.Code != http.StatusOK {
		t.Fatalf("signed out by a failed deletion: %d", rec.Code)
	}

	fake.setDown(false)
	if rec := b.post("/account/delete", url.Values{"confirm": {"delete"}}); rec.Code != http.StatusFound || fake.status("sub_mine") != "canceled" {
		t.Fatalf("retry = %d, subscription %s", rec.Code, fake.status("sub_mine"))
	}
}

func TestAccountDeletionWithNothingToCancel(t *testing.T) {
	srv, fake := billingServer(t)

	never := newPayer(t, srv, "never@example.com")
	fake.setDown(true)
	if err := srv.DeleteAccount(t.Context(), never.user.ID); err != nil || fake.total() != 0 {
		t.Fatalf("never a customer: %v after %d Stripe calls", err, fake.total())
	}
	fake.setDown(false)

	// Stripe has ended it and we have not heard: it is Stripe that counts.
	gone := newPayer(t, srv, "gone@example.com")
	gone.plan(t, "cus_gone", "sub_gone", "active")
	fake.setSubscription("sub_gone", "cus_gone", "canceled", "canceled")
	if err := srv.DeleteAccount(t.Context(), gone.user.ID); err != nil {
		t.Fatalf("already ended in Stripe: %v", err)
	}
}

// The admin command deletes as the account page does. Without Stripe
// settings it can't cancel, so it leaves a billed account alone.
func TestAdminDeleteCancelsSubscription(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routemate.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	fake := newFakeStripe(t)
	srv := New(store, Options{})
	b := newPayer(t, srv, "paying@example.com")
	b.plan(t, "cus_mine", "sub_mine", "active")
	fake.setSubscription("sub_mine", "cus_mine", "active", "active")
	remove := func(opts Options) error {
		return RunAdmin(t.Context(), []string{"--db", path, "delete", "paying@example.com"}, io.Discard, opts)
	}

	if err := remove(Options{}); err == nil {
		t.Fatal("deleted a billed account with no way to cancel it")
	}
	if _, err := store.GetUser(t.Context(), b.user.ID); err != nil {
		t.Fatalf("account gone: %v", err)
	}
	if err := remove(Options{Stripe: StripeConfig{SecretKey: "sk_test_fake", apiURL: fake.url}}); err != nil {
		t.Fatalf("admin delete: %v", err)
	}
	if got := fake.status("sub_mine"); got != "canceled" {
		t.Fatalf("subscription is %s after the admin deleted the account", got)
	}
}
