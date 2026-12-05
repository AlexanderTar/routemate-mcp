package hosted

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stripe/stripe-go/v87"
)

// StripeConfig is what billing needs from the operator.
type StripeConfig struct {
	// SecretKey is the API key; empty leaves billing off.
	SecretKey string
	// WebhookSecret signs the events Stripe sends.
	WebhookSecret string
	// PriceMonthly and PriceYearly are explicit price ids from the
	// environment. When set, checkout uses them instead of looking the
	// price up by its key.
	PriceMonthly string
	PriceYearly  string
	// apiURL replaces Stripe's API origin in tests.
	apiURL string
}

// The plans one subscription can be on.
const (
	planMonthly = "monthly"
	planYearly  = "yearly"
)

// priceLookupKeys name each plan's price in the Stripe catalogue, so no
// price id is configured.
var priceLookupKeys = map[string]string{
	planMonthly: "routemate_monthly",
	planYearly:  "routemate_yearly",
}

// grantsAccess reports whether a subscription status keeps a user's access:
// paid up, or in the card retry window.
func grantsAccess(status string) bool {
	return status == "active" || status == "past_due"
}

// billing talks to Stripe and records what Stripe says in the store.
type billing struct {
	store         *Store
	api           *stripe.Client
	webhookSecret string
	priceMonthly  string
	priceYearly   string
}

func newBilling(store *Store, cfg StripeConfig) *billing {
	backend := &stripe.BackendConfig{
		HTTPClient:      &http.Client{Timeout: 20 * time.Second},
		LeveledLogger:   &stripe.LeveledLogger{Level: stripe.LevelNull},
		EnableTelemetry: new(false),
	}
	if cfg.apiURL != "" {
		backend.URL = new(cfg.apiURL)
		backend.MaxNetworkRetries = new(int64(0))
	}
	return &billing{
		store:         store,
		api:           stripe.NewClient(cfg.SecretKey, stripe.WithBackends(stripe.NewBackendsWithConfig(backend))),
		webhookSecret: cfg.WebhookSecret,
		priceMonthly:  cfg.PriceMonthly,
		priceYearly:   cfg.PriceYearly,
	}
}

// customer returns the user's one Stripe customer, making and storing it
// first when there is none. It is stored before any Checkout Session, so
// whoever pays has a customer we know.
func (b *billing) customer(ctx context.Context, user User) (string, error) {
	id, err := b.store.GetStripeCustomer(ctx, user.ID)
	if !errors.Is(err, ErrNotFound) {
		return id, err
	}
	params := &stripe.CustomerCreateParams{Email: new(user.Email)}
	params.AddMetadata("user_id", user.ID)
	// Two clicks at once make one customer.
	params.SetIdempotencyKey("routemate-customer-" + user.ID)
	made, err := b.api.V1Customers.Create(ctx, params)
	if err != nil {
		return "", &stripeError{"create customer", err}
	}
	return made.ID, b.store.SetStripeCustomer(ctx, user.ID, made.ID)
}

// checkout starts a Checkout Session for a plan and returns its page.
// Stripe is the seller of record (Managed Payments) and handles tax.
func (b *billing) checkout(ctx context.Context, user User, plan, base, pending string) (string, error) {
	customer, err := b.customer(ctx, user)
	if err != nil {
		return "", err
	}
	price, err := b.resolvePrice(ctx, plan)
	if err != nil {
		return "", err
	}
	// Stripe fills in the placeholder, so it must not be escaped.
	success := base + "/billing/return?session_id={CHECKOUT_SESSION_ID}"
	if pending != "" {
		success += "&pending=" + url.QueryEscape(pending)
	}
	session, err := b.api.V1CheckoutSessions.Create(ctx, &stripe.CheckoutSessionCreateParams{
		Mode:              new("subscription"),
		Customer:          new(customer),
		ClientReferenceID: new(user.ID),
		LineItems:         []*stripe.CheckoutSessionCreateLineItemParams{{Price: new(price), Quantity: new(int64(1))}},
		ManagedPayments:   &stripe.CheckoutSessionCreateManagedPaymentsParams{Enabled: new(true)},
		SubscriptionData: &stripe.CheckoutSessionCreateSubscriptionDataParams{
			Metadata: map[string]string{"user_id": user.ID},
		},
		SuccessURL: new(success),
		CancelURL:  new(base + "/billing/cancelled"),
	})
	if err != nil {
		return "", &stripeError{"create checkout session", err}
	}
	return session.URL, nil
}

// resolvePrice returns the price id to sell for a plan: the explicit id
// from the environment first, the catalogue lookup second.
func (b *billing) resolvePrice(ctx context.Context, plan string) (string, error) {
	if plan == planYearly && b.priceYearly != "" {
		return b.priceYearly, nil
	}
	if plan == planMonthly && b.priceMonthly != "" {
		return b.priceMonthly, nil
	}
	return b.price(ctx, priceLookupKeys[plan])
}

// price returns the id of the active price with the lookup key.
func (b *billing) price(ctx context.Context, lookupKey string) (string, error) {
	params := &stripe.PriceListParams{LookupKeys: []*string{new(lookupKey)}, Active: new(true)}
	for price, err := range b.api.V1Prices.List(ctx, params).All(ctx) {
		if err != nil {
			return "", &stripeError{"find price", err}
		}
		return price.ID, nil
	}
	return "", &stripeError{"find price", fmt.Errorf("no active price %q", lookupKey)}
}

// portal starts a Customer Portal session and returns its page.
func (b *billing) portal(ctx context.Context, customer, returnURL string) (string, error) {
	session, err := b.api.V1BillingPortalSessions.Create(ctx, &stripe.BillingPortalSessionCreateParams{
		Customer: new(customer), ReturnURL: new(returnURL),
	})
	if err != nil {
		return "", &stripeError{"create portal session", err}
	}
	return session.URL, nil
}

// sync re-reads a subscription from Stripe and records what it says now for
// the user. Whatever pointed at the subscription is only a nudge.
func (b *billing) sync(ctx context.Context, userID, subscriptionID string) error {
	got, err := b.api.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return &stripeError{"read subscription", err}
	}
	if got.Customer == nil {
		return &stripeError{"read subscription", errors.New("no customer")}
	}
	return b.store.adoptSubscription(ctx, got.Customer.ID, subscriptionOf(userID, got))
}

// subscriptionOf is the part of a Stripe subscription the store keeps.
func subscriptionOf(userID string, s *stripe.Subscription) Subscription {
	sub := Subscription{UserID: userID, SubscriptionID: s.ID, Status: string(s.Status)}
	// A subscription has no period or price of its own; its one item does.
	if s.Items != nil && len(s.Items.Data) > 0 {
		item := s.Items.Data[0]
		if item.CurrentPeriodEnd != 0 {
			sub.CurrentPeriodEnd = new(time.Unix(item.CurrentPeriodEnd, 0).UTC())
		}
		if item.Price != nil && item.Price.Recurring != nil {
			sub.Plan = planMonthly
			if item.Price.Recurring.Interval == stripe.PriceRecurringIntervalYear {
				sub.Plan = planYearly
			}
		}
	}
	switch {
	case s.CancelAt != 0:
		sub.CancelAt = new(time.Unix(s.CancelAt, 0).UTC())
	case s.CancelAtPeriodEnd:
		sub.CancelAt = sub.CurrentPeriodEnd
	}
	return sub
}

// adoptSubscription records Stripe's current word on a subscription, unless
// that report must not replace what is stored. A subscription of another
// customer than the user's is never adopted.
//
// The read may be older than what is stored: the return page and the webhook
// both read and store, and a slow one can land second. So a report that goes
// backwards is dropped, and an old subscription never pushes out the one the
// user has now.
func (s *Store) adoptSubscription(ctx context.Context, customer string, sub Subscription) error {
	// One transaction on the one connection: nothing writes in between.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("hosted: adopt subscription: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var known string
	var storedID, storedStatus sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT c.customer_id, s.subscription_id, s.status FROM stripe_customers c
		 LEFT JOIN stripe_subscriptions s ON s.user_id = c.user_id WHERE c.user_id = ?`,
		sub.UserID).Scan(&known, &storedID, &storedStatus)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("hosted: adopt subscription: %w", err)
	case known != customer || staleReport(storedID.String, storedStatus.String, sub):
		return nil
	}
	if err := s.setStripeSubscription(ctx, tx, sub); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("hosted: adopt subscription: %w", err)
	}
	return nil
}

// staleReport reports whether a read of sub is old news next to the stored
// subscription id and status.
func staleReport(storedID, storedStatus string, sub Subscription) bool {
	switch {
	case storedID == "":
		return false
	case storedID != sub.SubscriptionID:
		// Another subscription takes over only if it gives access.
		return !grantsAccess(sub.Status)
	case ended(storedStatus):
		// An ended subscription never comes back.
		return !ended(sub.Status)
	default:
		// Payment only ever moves on from incomplete, never back to it.
		return grantsAccess(storedStatus) && strings.HasPrefix(sub.Status, "incomplete")
	}
}

// ended reports whether Stripe will never bill a subscription again.
func ended(status string) bool {
	return status == "canceled" || status == "incomplete_expired"
}

// CancelSubscription is the account deletion hook: it ends everything that
// could bill the user, at once. An open Checkout is expired so it can't be
// paid afterwards, and the customer is asked for its subscriptions, as one
// may exist that was never recorded here. The first failure stops it, and
// running it again finishes the job.
func (b *billing) CancelSubscription(ctx context.Context, userID string) error {
	customer, err := b.store.GetStripeCustomer(ctx, userID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	open := &stripe.CheckoutSessionListParams{Customer: new(customer), Status: new("open")}
	for session, err := range b.api.V1CheckoutSessions.List(ctx, open).All(ctx) {
		if err != nil {
			return &stripeError{"list checkout sessions", err}
		}
		if _, err := b.api.V1CheckoutSessions.Expire(ctx, session.ID, nil); err != nil {
			return &stripeError{"expire checkout session", err}
		}
	}
	all := &stripe.SubscriptionListParams{Customer: new(customer), Status: new("all")}
	for s, err := range b.api.V1Subscriptions.List(ctx, all).All(ctx) {
		if err != nil {
			return &stripeError{"list subscriptions", err}
		}
		if ended(string(s.Status)) {
			continue
		}
		if _, err := b.api.V1Subscriptions.Cancel(ctx, s.ID, nil); err != nil {
			return &stripeError{"cancel subscription", err}
		}
	}
	return nil
}

// stripeError is a failed call to Stripe, as opposed to one of ours.
type stripeError struct {
	doing string
	err   error
}

func (e *stripeError) Error() string { return "hosted: stripe: " + e.doing + ": " + e.err.Error() }

func (e *stripeError) Unwrap() error { return e.err }

// logBilling records a billing failure, about what attrs name. Stripe's own
// error text can quote what was sent, so only its status and code are kept.
func logBilling(err error, attrs ...any) {
	if api, ok := errors.AsType[*stripe.Error](err); ok {
		if call, ok := errors.AsType[*stripeError](err); ok {
			attrs = append(attrs, "doing", call.doing)
		}
		attrs = append(attrs, "status", api.HTTPStatusCode, "code", api.Code, "request", api.RequestID)
	} else {
		attrs = append(attrs, "error", err)
	}
	slog.Error("billing failed", attrs...)
}

// billingFailed answers a request whose billing step failed.
func (s *Server) billingFailed(w http.ResponseWriter, userID string, err error) {
	logBilling(err, "user", userID)
	status, message := http.StatusInternalServerError, "Something went wrong on our side. Try again in a moment."
	if _, ok := errors.AsType[*stripeError](err); ok {
		status, message = http.StatusBadGateway, "We could not reach our payment provider. Try again in a moment."
	}
	s.accountMessage(w, status, "Payment is not available", message)
}

// accountMessage is a problem page for someone signed in.
func (s *Server) accountMessage(w http.ResponseWriter, status int, title, message string) {
	s.writeResult(w, status, "account", result{
		Tone: "danger", Icon: "alert", Title: title, Lede: message, Actions: []action{toAccount, toHome},
	})
}

// serveCheckout sends a signed-in user without a plan to Stripe Checkout.
func (s *Server) serveCheckout(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	planName := cmp.Or(r.PostForm.Get("plan"), planMonthly)
	if _, ok := priceLookupKeys[planName]; !ok {
		s.accountMessage(w, http.StatusBadRequest, "Choose a plan", "Go back and choose monthly or yearly.")
		return
	}
	// pending is the app waiting to be connected once the user has paid.
	pending := r.PostForm.Get("pending")
	if _, ok := s.pendingClient(r, pending); pending != "" && !ok {
		s.accountMessage(w, http.StatusBadRequest, "Cannot start this payment", "The app to connect afterwards is not one we know. Start again from your assistant.")
		return
	}
	plan, err := s.planOf(r.Context(), sess.UserID)
	if err != nil {
		s.billingFailed(w, sess.UserID, err)
		return
	}
	access, err := s.store.Access(r.Context(), sess.UserID)
	if err != nil {
		s.billingFailed(w, sess.UserID, err)
		return
	}
	switch {
	case access.Suspended:
		s.accountMessage(w, http.StatusForbidden, "Account suspended", "This account is suspended, so a plan can't be bought for it.")
		return
	case plan.State != planNew:
		s.accountMessage(w, http.StatusConflict, "You already have a plan", "There is nothing to buy. Your account page shows your plan.")
		return
	}
	user, err := s.store.GetUser(r.Context(), sess.UserID)
	if err != nil {
		s.billingFailed(w, sess.UserID, err)
		return
	}
	target, err := s.billing.checkout(r.Context(), user, planName, s.issuer(), pending)
	if err != nil {
		s.billingFailed(w, sess.UserID, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// servePortal sends a user with a Stripe customer to the Customer Portal.
func (s *Server) servePortal(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	customer, err := s.store.GetStripeCustomer(r.Context(), sess.UserID)
	if errors.Is(err, ErrNotFound) {
		s.accountMessage(w, http.StatusBadRequest, "No billing yet", "You have no subscription to manage yet.")
		return
	}
	if err != nil {
		s.billingFailed(w, sess.UserID, err)
		return
	}
	target, err := s.billing.portal(r.Context(), customer, s.issuer()+"/account")
	if err != nil {
		s.billingFailed(w, sess.UserID, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// serveBillingReturn is where Stripe sends the user after paying. It reads
// the Checkout Session and its subscription from Stripe rather than wait for
// the webhook, and believes only a session made for this user.
func (s *Server) serveBillingReturn(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionOf(r)
	if !ok {
		http.Redirect(w, r, "/signin?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	q := r.URL.Query()
	id, pending := q.Get("session_id"), q.Get("pending")
	client, pendingOK := s.pendingClient(r, pending)
	if !stripeID(id) || pending != "" && !pendingOK {
		s.accountMessage(w, http.StatusBadRequest, "Cannot confirm this payment", "This payment link is not valid. Your account page shows your plan.")
		return
	}
	checkout, err := s.billing.api.V1CheckoutSessions.Retrieve(r.Context(), id, nil)
	if err != nil {
		s.billingFailed(w, sess.UserID, &stripeError{"read checkout session", err})
		return
	}
	customer, err := s.store.GetStripeCustomer(r.Context(), sess.UserID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		s.billingFailed(w, sess.UserID, err)
		return
	}
	if customer == "" || checkout.Customer == nil || checkout.Customer.ID != customer || checkout.ClientReferenceID != sess.UserID {
		s.accountMessage(w, http.StatusForbidden, "Cannot confirm this payment", "This payment does not belong to your account.")
		return
	}
	plan := planView{State: planNew}
	if checkout.Subscription != nil {
		if err := s.billing.sync(r.Context(), sess.UserID, checkout.Subscription.ID); err != nil {
			s.billingFailed(w, sess.UserID, err)
			return
		}
		if plan, err = s.planOf(r.Context(), sess.UserID); err != nil {
			s.billingFailed(w, sess.UserID, err)
			return
		}
	}
	if plan.State == planNew {
		s.writePending(w, q)
		return
	}
	card := s.planCardOf(plan)
	body := result{
		Tone: "success", Icon: "check", Title: "You're subscribed",
		Lede:  "Thanks. The journey tools are ready in every assistant you connect.",
		Facts: []fact{{"Plan", card.Label}},
		Actions: []action{
			{Label: "Connect an assistant", URL: "/#connect", Class: "btn--primary"},
			{Label: "Your account", URL: "/account", Class: "btn--secondary"},
		},
		Hint: "Stripe emails your receipt.",
	}
	if card.Date != "" {
		body.Facts = append(body.Facts, fact{card.DateLabel, card.Date})
	}
	if pending != "" {
		name, _, _ := appHost(client.ID, hostOf(client.RedirectURIs))
		body.Lede = "One more step: allow " + name + " to use the journey tools."
		body.Actions = []action{{Label: "Continue connecting " + name, URL: pending, Class: "btn--primary btn--lg", After: "arrow"}}
	}
	s.writeResult(w, http.StatusOK, "account", body)
}

// The pending page looks again this often at most before it leaves it to the
// user.
const pendingChecks = 10

// writePending says the payment is not confirmed yet. It reloads itself a
// limited number of times, and not at all once the user has said stop.
func (s *Server) writePending(w http.ResponseWriter, q url.Values) {
	try := 1
	if n, err := strconv.Atoi(q.Get("try")); err == nil && n > 1 {
		try = n
	}
	here := func(extra ...string) string {
		query := url.Values{"session_id": {q.Get("session_id")}}
		if pending := q.Get("pending"); pending != "" {
			query.Set("pending", pending)
		}
		for i := 0; i+1 < len(extra); i += 2 {
			query.Set(extra[i], extra[i+1])
		}
		return "/billing/return?" + query.Encode()
	}
	again := action{Label: "Check again", URL: here(), Class: "btn--secondary", Icon: "refresh"}
	body := result{
		Tone: "neutral", Icon: "clock", Title: "Confirming your payment",
		Lede:    "Stripe has your payment and is telling us about it. This usually takes a few seconds.",
		Actions: []action{again, {Label: "Stop checking", URL: here("auto", "0"), Class: "btn--ghost"}},
		Hint:    "This page checks again by itself every 3 seconds, for up to 30 seconds.",
	}
	p := page{Nav: "account"}
	if q.Get("auto") != "0" && try <= pendingChecks {
		p.Refresh = here("try", strconv.Itoa(try+1))
	} else {
		again.Class = "btn--primary"
		body.Title = "Still confirming your payment"
		body.Lede = "Stripe hasn't told us about your payment yet. It's safe to wait: you won't be charged twice."
		body.Actions = []action{again, {Label: "Your account", URL: "/account", Class: "btn--secondary"}}
		body.Hint = "This page has stopped checking by itself. If your plan isn't active within a few minutes, email"
		body.Contact = true
	}
	p.Title, p.Body = body.Title, body
	s.writePage(w, http.StatusOK, "result", p)
}

// serveBillingCancelled is where Stripe sends a user who left Checkout.
func (s *Server) serveBillingCancelled(w http.ResponseWriter, _ *http.Request) {
	s.writeResult(w, http.StatusOK, "account", result{
		Tone: "neutral", Icon: "x", Title: "Payment cancelled",
		Lede: "You left the payment page, so nothing was charged and you have no plan yet.",
		Actions: []action{
			{Label: "Choose a plan", URL: "/account#plan-h", Class: "btn--primary"},
			{Label: "Your account", URL: "/account", Class: "btn--secondary"},
		},
	})
}

// stripeID reports whether an id from a request can only be one path
// segment of a Stripe URL: letters, digits and underscores.
func stripeID(id string) bool {
	return id != "" && len(id) <= 255 && !strings.ContainsFunc(id, func(c rune) bool {
		return c != '_' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z')
	})
}

// The plan states the account page shows.
const (
	planNew           = "new"
	planActive        = "active"
	planCancelling    = "cancelling"
	planPastDue       = "past_due"
	planComplimentary = "complimentary"
)

// planView is the account page's plan section.
type planView struct {
	State string
	// Plan is monthly or yearly, empty without a paid plan.
	Plan string
	// Date is the renewal, end or payment due date.
	Date *time.Time
}

// planOf reads where a user's plan stands.
func (s *Server) planOf(ctx context.Context, userID string) (planView, error) {
	access, err := s.store.Access(ctx, userID)
	if err != nil {
		return planView{}, err
	}
	if access.Comped {
		return planView{State: planComplimentary}, nil
	}
	sub, err := s.store.GetStripeSubscription(ctx, userID)
	if errors.Is(err, ErrNotFound) || err == nil && !grantsAccess(sub.Status) {
		return planView{State: planNew}, nil
	}
	if err != nil {
		return planView{}, err
	}
	view := planView{State: planActive, Plan: sub.Plan, Date: sub.CurrentPeriodEnd}
	switch {
	case sub.Status == "past_due":
		view.State = planPastDue
	case sub.CancelAt != nil:
		view.State, view.Date = planCancelling, sub.CancelAt
	}
	return view, nil
}

// planCardOf words a plan for the pages.
func (s *Server) planCardOf(plan planView) *planCard {
	card := &planCard{State: plan.State}
	prices := s.prices()
	switch plan.Plan {
	case planMonthly:
		card.Label = "Monthly · " + pounds(prices.Monthly) + " a month"
	case planYearly:
		card.Label = "Yearly · " + pounds(prices.Yearly) + " a year"
	}
	card.DateLabel = map[string]string{planActive: "Renews", planPastDue: "Payment due", planCancelling: "Access until"}[plan.State]
	if plan.Date != nil {
		card.Date = longDate(*plan.Date)
	}
	return card
}
