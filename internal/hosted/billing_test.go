package hosted

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const testWebhookSecret = "whsec_test_secret"

// billingServer is a hosted server whose Stripe is the fake.
func billingServer(t *testing.T) (*Server, *fakeStripe) {
	t.Helper()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	fake := newFakeStripe(t)
	return New(store, Options{
		BaseURL: "https://routemate.city",
		Stripe:  StripeConfig{SecretKey: "sk_test_fake", WebhookSecret: testWebhookSecret, apiURL: fake.url},
	}), fake
}

// payer is one signed-in user with their browser session.
type payer struct {
	srv    *Server
	user   User
	cookie *http.Cookie
	csrf   string
}

func newPayer(t *testing.T, srv *Server, email string) payer {
	t.Helper()
	user, err := srv.store.CreateUser(t.Context(), email)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	cookie := signInThroughSession(t, srv, user)
	return payer{srv: srv, user: user, cookie: cookie, csrf: csrfFor(cookie.Value)}
}

func (b payer) get(target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "https://routemate.city"+target, nil)
	req.AddCookie(b.cookie)
	rec := httptest.NewRecorder()
	b.srv.ServeHTTP(rec, req)
	return rec
}

func (b payer) post(target string, form url.Values) *httptest.ResponseRecorder {
	if form == nil {
		form = url.Values{}
	}
	if !form.Has("csrf_token") {
		form.Set("csrf_token", b.csrf)
	}
	return postWithCookie(b.srv, target, form, b.cookie)
}

// plan stores a subscription for the payer, as a past sync would.
func (b payer) plan(t *testing.T, customer, subscription, status string) {
	t.Helper()
	if err := b.srv.store.SetStripeCustomer(t.Context(), b.user.ID, customer); err != nil {
		t.Fatalf("set customer: %v", err)
	}
	if err := b.srv.store.SetStripeSubscription(t.Context(), Subscription{UserID: b.user.ID, SubscriptionID: subscription, Status: status}); err != nil {
		t.Fatalf("set subscription: %v", err)
	}
}

func (b payer) subscription(t *testing.T) Subscription {
	t.Helper()
	sub, err := b.srv.store.GetStripeSubscription(t.Context(), b.user.ID)
	if err != nil {
		t.Fatalf("get subscription: %v", err)
	}
	return sub
}

// Checkout is a subscription session for the user's one Stripe customer, on
// the price found by its lookup key, with Stripe as the seller of record.
func TestCheckout(t *testing.T) {
	srv, fake := billingServer(t)
	b := newPayer(t, srv, "buyer@example.com")

	for _, tc := range []struct{ plan, price string }{
		{"monthly", fakeMonthlyPrice},
		{"yearly", fakeYearlyPrice},
		{"", fakeMonthlyPrice},
	} {
		rec := b.post("/billing/checkout", url.Values{"plan": {tc.plan}})
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "https://checkout.stripe.example/c/pay/new" {
			t.Fatalf("plan %q: %d to %q, want a redirect to Checkout", tc.plan, rec.Code, rec.Header().Get("Location"))
		}
		calls := fake.sent(http.MethodPost, "/v1/checkout/sessions")
		form := calls[len(calls)-1].form
		for key, want := range map[string]string{
			"mode":                                 "subscription",
			"customer":                             "cus_fake1",
			"line_items[0][price]":                 tc.price,
			"line_items[0][quantity]":              "1",
			"managed_payments[enabled]":            "true",
			"client_reference_id":                  b.user.ID,
			"subscription_data[metadata][user_id]": b.user.ID,
			"success_url":                          "https://routemate.city/billing/return?session_id={CHECKOUT_SESSION_ID}",
			"cancel_url":                           "https://routemate.city/billing/cancelled",
		} {
			if got := form.Get(key); got != want {
				t.Errorf("plan %q: %s = %q, want %q", tc.plan, key, got, want)
			}
		}
	}
	customers := fake.sent(http.MethodPost, "/v1/customers")
	if len(customers) != 1 {
		t.Fatalf("customers made = %d, want one per user", len(customers))
	}
	if got := customers[0].form; got.Get("email") != "buyer@example.com" || got.Get("metadata[user_id]") != b.user.ID || customers[0].idempotency == "" {
		t.Errorf("customer = %v (idempotency %q), want the user's, made idempotently", got, customers[0].idempotency)
	}
	if id, err := srv.store.GetStripeCustomer(t.Context(), b.user.ID); err != nil || id != "cus_fake1" {
		t.Errorf("stored customer = %q, %v", id, err)
	}
}

// An explicit price id from the environment is used as-is: the catalogue
// lookup is skipped, so a renamed lookup key cannot break checkout.
func TestCheckoutExplicitPriceIDs(t *testing.T) {
	srv, fake := billingServer(t)
	srv.billing.priceMonthly = "price_explicit_monthly"
	srv.billing.priceYearly = "price_explicit_yearly"
	b := newPayer(t, srv, "explicit@example.com")

	for _, tc := range []struct{ plan, price string }{
		{"monthly", "price_explicit_monthly"},
		{"yearly", "price_explicit_yearly"},
	} {
		rec := b.post("/billing/checkout", url.Values{"plan": {tc.plan}})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("plan %q: status = %d, want a redirect to Checkout", tc.plan, rec.Code)
		}
		calls := fake.sent(http.MethodPost, "/v1/checkout/sessions")
		if got := calls[len(calls)-1].form.Get("line_items[0][price]"); got != tc.price {
			t.Errorf("plan %q: price = %q, want %q", tc.plan, got, tc.price)
		}
	}
	if prices := fake.sent(http.MethodGet, "/v1/prices"); len(prices) != 0 {
		t.Errorf("price lookups = %d, want none with explicit ids", len(prices))
	}
}

// No Checkout Session is made for a request that is not this browser's, for
// a plan that does not exist, or for someone who has nothing to buy.
func TestCheckoutRefused(t *testing.T) {
	srv, fake := billingServer(t)
	buyer := newPayer(t, srv, "buyer@example.com")
	paying := newPayer(t, srv, "paying@example.com")
	paying.plan(t, "cus_paying", "sub_paying", "active")
	late := newPayer(t, srv, "late@example.com")
	late.plan(t, "cus_late", "sub_late", "past_due")
	comped := newPayer(t, srv, "friend@example.com")
	if err := srv.store.SetComped(t.Context(), comped.user.ID, true); err != nil {
		t.Fatal(err)
	}
	suspended := newPayer(t, srv, "bad@example.com")
	if err := srv.store.SetSuspended(t.Context(), suspended.user.ID, true); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		who    payer
		form   url.Values
		status int
	}{
		"unknown plan": {buyer, url.Values{"plan": {"lifetime"}}, http.StatusBadRequest},
		"forged csrf":  {buyer, url.Values{"csrf_token": {"rm_csrf_forged"}}, http.StatusForbidden},
		"already paid": {paying, nil, http.StatusConflict},
		"in retry":     {late, nil, http.StatusConflict},
		"comped":       {comped, nil, http.StatusConflict},
		"suspended":    {suspended, nil, http.StatusForbidden},
	} {
		if rec := tc.who.post("/billing/checkout", tc.form); rec.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", name, rec.Code, tc.status)
		}
	}
	if rec := postWithCookie(srv, "/billing/checkout", url.Values{}); rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/signin") {
		t.Errorf("signed out: %d to %q, want sign-in", rec.Code, rec.Header().Get("Location"))
	}
	if n := fake.total(); n != 0 {
		t.Fatalf("a refused checkout reached Stripe %d times", n)
	}

	fake.setDown(true)
	if rec := buyer.post("/billing/checkout", nil); rec.Code != http.StatusBadGateway {
		t.Errorf("Stripe down: status = %d, want 502", rec.Code)
	}
}

// The portal opens on the user's own customer and comes back to the account.
func TestPortal(t *testing.T) {
	srv, fake := billingServer(t)
	b := newPayer(t, srv, "buyer@example.com")

	if rec := b.post("/billing/portal", nil); rec.Code != http.StatusBadRequest || fake.total() != 0 {
		t.Fatalf("no customer: status = %d after %d Stripe calls, want 400 and none", rec.Code, fake.total())
	}
	b.plan(t, "cus_mine", "sub_mine", "active")
	if rec := b.post("/billing/portal", url.Values{"csrf_token": {"rm_csrf_forged"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("forged csrf: status = %d, want 403", rec.Code)
	}
	rec := b.post("/billing/portal", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "https://billing.stripe.example/p/session/new" {
		t.Fatalf("portal: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	calls := fake.sent(http.MethodPost, "/v1/billing_portal/sessions")
	if len(calls) != 1 || calls[0].form.Get("customer") != "cus_mine" || calls[0].form.Get("return_url") != "https://routemate.city/account" {
		t.Fatalf("portal sessions = %+v", calls)
	}
}

// Coming back from Checkout reads the session and the subscription from
// Stripe, and believes only a session made for this user's customer.
func TestBillingReturn(t *testing.T) {
	srv, fake := billingServer(t)
	b := newPayer(t, srv, "buyer@example.com")
	if err := srv.store.SetStripeCustomer(t.Context(), b.user.ID, "cus_mine"); err != nil {
		t.Fatal(err)
	}
	fake.setSubscription("sub_theirs", "cus_theirs", "active", "active")
	fake.setSubscription("sub_mine", "cus_mine", "active", "active")
	fake.setSession("cs_test_theirs", "cus_theirs", "user_other", "sub_theirs")
	fake.setSession("cs_test_forged", "cus_theirs", b.user.ID, "sub_theirs")
	fake.setSession("cs_test_open", "cus_mine", b.user.ID, "")
	fake.setSession("cs_test_paid", "cus_mine", b.user.ID, "sub_mine")

	for target, status := range map[string]int{
		"/billing/return":                            http.StatusBadRequest,
		"/billing/return?session_id=..%2Fprices":     http.StatusBadRequest,
		"/billing/return?session_id=cs_test_theirs":  http.StatusForbidden,
		"/billing/return?session_id=cs_test_forged":  http.StatusForbidden,
		"/billing/return?session_id=cs_test_unknown": http.StatusBadGateway,
		"/billing/return?session_id=cs_test_open":    http.StatusOK,
	} {
		if rec := b.get(target); rec.Code != status {
			t.Errorf("%s: status = %d, want %d", target, rec.Code, status)
		}
	}
	if _, err := srv.store.GetStripeSubscription(t.Context(), b.user.ID); err == nil {
		t.Fatal("a refused or unfinished return stored a subscription")
	}

	rec := b.get("/billing/return?session_id=cs_test_paid")
	if rec.Code != http.StatusOK {
		t.Fatalf("paid return: %d, want the success page", rec.Code)
	}
	sub := b.subscription(t)
	if sub.SubscriptionID != "sub_mine" || sub.Status != "active" || sub.Plan != "monthly" ||
		sub.CurrentPeriodEnd == nil || sub.CurrentPeriodEnd.Unix() != 1798999024 || sub.CancelAt != nil {
		t.Fatalf("stored subscription = %+v", sub)
	}
}

// The account page offers Checkout to someone without a plan and the portal
// to someone with one; without Stripe settings there is no billing at all.
func TestAccountPagePlan(t *testing.T) {
	srv, _ := billingServer(t)
	b := newPayer(t, srv, "buyer@example.com")
	offers := func() (checkout, portal bool) {
		t.Helper()
		rec := b.get("/account")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /account = %d", rec.Code)
		}
		body := rec.Body.String()
		return strings.Contains(body, `action="/billing/checkout"`), strings.Contains(body, `action="/billing/portal"`)
	}
	if checkout, portal := offers(); !checkout || portal {
		t.Errorf("new account: checkout %v portal %v, want only checkout", checkout, portal)
	}
	b.plan(t, "cus_mine", "sub_mine", "active")
	if checkout, portal := offers(); checkout || !portal {
		t.Errorf("subscribed: checkout %v portal %v, want only the portal", checkout, portal)
	}
	b.plan(t, "cus_mine", "sub_mine", "canceled")
	if checkout, _ := offers(); !checkout {
		t.Error("ended plan: no way to subscribe again")
	}
	if err := srv.store.SetComped(t.Context(), b.user.ID, true); err != nil {
		t.Fatal(err)
	}
	if checkout, _ := offers(); checkout {
		t.Error("comped: offered something to pay for")
	}

	free := New(srv.store, Options{BaseURL: "https://routemate.city"})
	b.srv = free
	if checkout, portal := offers(); checkout || portal {
		t.Errorf("billing off: checkout %v portal %v, want neither", checkout, portal)
	}
	if rec := b.post("/billing/checkout", nil); rec.Code != http.StatusNotFound {
		t.Errorf("billing off: checkout = %d, want 404", rec.Code)
	}
}
