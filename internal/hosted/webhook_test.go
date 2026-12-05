package hosted

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87/webhook"
)

// The ids in the recorded events.
const (
	recordedCustomer     = "cus_Vk8WVfIgIUzQeV"
	recordedSubscription = "sub_1UieFgTestAcct00823GFuR6"
)

// event is a recorded event under its own id.
func event(t *testing.T, name, id string) []byte {
	t.Helper()
	body := fixture(t, "event_"+name)
	body["id"] = id
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func sign(body []byte, secret string, at time.Time) string {
	return webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: body, Secret: secret, Timestamp: at}).Header
}

// deliver posts an event as Stripe does: no cookies, only the signature.
func deliver(srv *Server, body []byte, signature string) int {
	req := httptest.NewRequest(http.MethodPost, "https://routemate.city/billing/webhook", strings.NewReader(string(body)))
	if signature != "" {
		req.Header.Set("Stripe-Signature", signature)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec.Code
}

func signedDelivery(srv *Server, body []byte) int {
	return deliver(srv, body, sign(body, testWebhookSecret, time.Now()))
}

// recordedPayer is a user who is the recorded events' customer.
func recordedPayer(t *testing.T, srv *Server) payer {
	t.Helper()
	b := newPayer(t, srv, "fixture@example.com")
	if err := srv.store.SetStripeCustomer(t.Context(), b.user.ID, recordedCustomer); err != nil {
		t.Fatalf("set customer: %v", err)
	}
	return b
}

func TestWebhookRefusesUnsigned(t *testing.T) {
	srv, fake := billingServer(t)
	b := recordedPayer(t, srv)
	fake.setSubscription(recordedSubscription, recordedCustomer, "active", "active")
	body := event(t, "subscription_created", "evt_refused")
	now := time.Now()

	for name, signature := range map[string]string{
		"missing":      "",
		"garbage":      "hello",
		"wrong secret": sign(body, "whsec_other", now),
		"other body":   sign(event(t, "subscription_created", "evt_other"), testWebhookSecret, now),
		"replayed":     sign(body, testWebhookSecret, now.Add(-time.Hour)),
	} {
		if status := deliver(srv, body, signature); status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, status)
		}
	}
	// Without a signing secret nothing can be verified, so nothing is taken:
	// not even an event signed with the empty key.
	unsigned := New(srv.store, Options{Stripe: StripeConfig{SecretKey: "sk_test_fake", apiURL: fake.url}})
	if status := deliver(unsigned, body, sign(body, "", now)); status == http.StatusOK {
		t.Error("an event was accepted with no webhook secret")
	}
	huge := []byte(`{"id":"evt_huge","padding":"` + strings.Repeat("x", 1<<20) + `"}`)
	if status := signedDelivery(srv, huge); status != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized: status = %d, want 413", status)
	}
	if fake.total() != 0 {
		t.Fatalf("a refused event reached Stripe %d times", fake.total())
	}
	if _, err := srv.store.GetStripeSubscription(t.Context(), b.user.ID); err == nil {
		t.Fatal("a refused event stored a subscription")
	}
}

// An event is only a nudge: whatever it says, the stored state is what Stripe
// answers when asked for the subscription.
func TestWebhookRereads(t *testing.T) {
	srv, fake := billingServer(t)
	b := recordedPayer(t, srv)
	for _, tc := range []struct{ event, status string }{
		{"checkout_completed", "active"},
		{"subscription_created", "past_due"},
		{"subscription_updated", "unpaid"},
		{"invoice_paid", "active"},
		{"invoice_payment_failed", "past_due"},
		{"subscription_deleted", "canceled"},
	} {
		fake.setSubscription(recordedSubscription, recordedCustomer, "active", tc.status)
		if status := signedDelivery(srv, event(t, tc.event, "evt_"+tc.event)); status != http.StatusOK {
			t.Fatalf("%s: status = %d", tc.event, status)
		}
		if got := b.subscription(t); got.Status != tc.status || got.SubscriptionID != recordedSubscription {
			t.Errorf("%s: stored %+v, want %s as Stripe says", tc.event, got, tc.status)
		}
	}
}

func TestWebhookCancelAtPeriodEnd(t *testing.T) {
	srv, fake := billingServer(t)
	b := recordedPayer(t, srv)
	fake.setSubscription(recordedSubscription, recordedCustomer, "cancelling", "active")
	if status := signedDelivery(srv, event(t, "subscription_updated", "evt_cancelling")); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if got := b.subscription(t); got.CancelAt == nil || got.CancelAt.Unix() != 1798999024 || got.Status != "active" {
		t.Fatalf("stored %+v, want active until the cancellation date", got)
	}
}

func TestWebhookDuplicatesAndRetries(t *testing.T) {
	srv, fake := billingServer(t)
	b := recordedPayer(t, srv)
	fake.setSubscription(recordedSubscription, recordedCustomer, "active", "active")
	body := event(t, "invoice_paid", "evt_once")

	// A delivery that fails is not remembered, so Stripe's retry is handled.
	fake.setDown(true)
	if status := signedDelivery(srv, body); status != http.StatusInternalServerError {
		t.Fatalf("Stripe down: status = %d, want 500", status)
	}
	fake.setDown(false)
	if status := signedDelivery(srv, body); status != http.StatusOK {
		t.Fatalf("retry: status = %d", status)
	}
	reads := fake.total()
	fake.setSubscription(recordedSubscription, recordedCustomer, "canceled", "canceled")
	if status := signedDelivery(srv, body); status != http.StatusOK {
		t.Fatalf("duplicate: status = %d", status)
	}
	if fake.total() != reads || b.subscription(t).Status != "active" {
		t.Fatalf("a duplicate event was handled again: %d reads, %+v", fake.total()-reads, b.subscription(t))
	}
}

// Events that are about nobody here, or nothing we keep, are accepted and
// change nothing.
func TestWebhookIgnores(t *testing.T) {
	srv, fake := billingServer(t)
	stranger := newPayer(t, srv, "stranger@example.com")
	fake.setSubscription(recordedSubscription, recordedCustomer, "active", "active")
	for name, body := range map[string][]byte{
		"unknown customer": event(t, "subscription_created", "evt_unknown"),
		"other type":       []byte(`{"id":"evt_type","object":"event","type":"customer.updated","data":{"object":{"id":"cus_x","object":"customer"}}}`),
		"no subscription":  []byte(`{"id":"evt_oneoff","object":"event","type":"invoice.paid","data":{"object":{"id":"in_x","customer":"` + recordedCustomer + `","parent":null}}}`),
	} {
		if status := signedDelivery(srv, body); status != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", name, status)
		}
	}
	if fake.total() != 0 {
		t.Errorf("Stripe was asked %d times about events that name nobody here", fake.total())
	}
	if _, err := srv.store.GetStripeSubscription(t.Context(), stranger.user.ID); err == nil {
		t.Error("someone else's event stored a subscription")
	}
}

// Stripe does not promise order, and a slow read can land after a newer one:
// a report that is older than what is stored is dropped.
func TestWebhookStaleReports(t *testing.T) {
	const old = "sub_older"
	for name, tc := range map[string]struct {
		stored, storedStatus     string
		reported, reportedStatus string
		customer                 string
		want, wantStatus         string
	}{
		"incomplete after active":     {recordedSubscription, "active", recordedSubscription, "incomplete", recordedCustomer, recordedSubscription, "active"},
		"expired after past_due":      {recordedSubscription, "past_due", recordedSubscription, "incomplete_expired", recordedCustomer, recordedSubscription, "past_due"},
		"active after canceled":       {recordedSubscription, "canceled", recordedSubscription, "active", recordedCustomer, recordedSubscription, "canceled"},
		"past_due after canceled":     {recordedSubscription, "canceled", recordedSubscription, "past_due", recordedCustomer, recordedSubscription, "canceled"},
		"old subscription ends":       {old, "active", recordedSubscription, "canceled", recordedCustomer, old, "active"},
		"another customer's":          {old, "canceled", recordedSubscription, "active", "cus_other", old, "canceled"},
		"canceled is news":            {recordedSubscription, "active", recordedSubscription, "canceled", recordedCustomer, recordedSubscription, "canceled"},
		"incomplete becomes active":   {recordedSubscription, "incomplete", recordedSubscription, "active", recordedCustomer, recordedSubscription, "active"},
		"new plan after an ended one": {old, "canceled", recordedSubscription, "active", recordedCustomer, recordedSubscription, "active"},
		"unpaid recovers":             {recordedSubscription, "unpaid", recordedSubscription, "active", recordedCustomer, recordedSubscription, "active"},
	} {
		t.Run(name, func(t *testing.T) {
			srv, fake := billingServer(t)
			b := recordedPayer(t, srv)
			b.plan(t, recordedCustomer, tc.stored, tc.storedStatus)
			fake.setSubscription(tc.reported, tc.customer, "active", tc.reportedStatus)
			if status := signedDelivery(srv, event(t, "subscription_updated", "evt_stale")); status != http.StatusOK {
				t.Fatalf("status = %d", status)
			}
			if got := b.subscription(t); got.SubscriptionID != tc.want || got.Status != tc.wantStatus {
				t.Fatalf("stored %s %s, want %s %s", got.SubscriptionID, got.Status, tc.want, tc.wantStatus)
			}
		})
	}
}
