package hosted

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

// maxEventBytes bounds a webhook body; Stripe's events are a few kilobytes.
const maxEventBytes = 256 << 10

// serveWebhook takes Stripe's events. The answer says only whether Stripe
// should send the event again.
func (s *Server) serveWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEventBytes))
	if err != nil {
		status := http.StatusBadRequest
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			status = http.StatusRequestEntityTooLarge
		}
		w.WriteHeader(status)
		return
	}
	// With no secret the signature would prove nothing.
	if s.billing.webhookSecret == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// The event is only a nudge, so an event written by another API version
	// is as good as any other.
	event, err := webhook.ConstructEventWithOptions(body, r.Header.Get("Stripe-Signature"), s.billing.webhookSecret,
		webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if err := s.billing.handle(r.Context(), event); err != nil {
		logBilling(err, "event", event.ID)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// handle applies an event once. Only a handled event is remembered, so one
// that failed is tried again when Stripe resends it.
func (b *billing) handle(ctx context.Context, event stripe.Event) error {
	seen, err := b.store.SeenEvent(ctx, event.ID)
	if err != nil || seen {
		return err
	}
	customer, subscription, err := eventSubscription(event)
	if err != nil {
		return err
	}
	if customer != "" && subscription != "" {
		userID, err := b.store.userByStripeCustomer(ctx, customer)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return err
		default:
			if err := b.sync(ctx, userID, subscription); err != nil {
				return err
			}
		}
	}
	return b.store.MarkEventSeen(ctx, event.ID)
}

// eventSubscription names the customer and subscription an event is about,
// found where its type keeps them. Nothing else in an event is believed.
func eventSubscription(event stripe.Event) (customer, subscription string, err error) {
	var object struct {
		ID           string `json:"id"`
		Customer     string `json:"customer"`
		Subscription string `json:"subscription"`
		Parent       struct {
			SubscriptionDetails struct {
				Subscription string `json:"subscription"`
			} `json:"subscription_details"`
		} `json:"parent"`
	}
	switch event.Type {
	case "checkout.session.completed", "invoice.paid", "invoice.payment_failed",
		"customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted",
		"customer.subscription.paused", "customer.subscription.resumed":
	default:
		return "", "", nil
	}
	if event.Data == nil {
		return "", "", errors.New("hosted: event without data")
	}
	if err := json.Unmarshal(event.Data.Raw, &object); err != nil {
		return "", "", fmt.Errorf("hosted: event object: %w", err)
	}
	switch event.Type {
	case "checkout.session.completed":
		subscription = object.Subscription
	case "invoice.paid", "invoice.payment_failed":
		subscription = object.Parent.SubscriptionDetails.Subscription
	default:
		subscription = object.ID
	}
	return object.Customer, subscription, nil
}

func (s *Store) userByStripeCustomer(ctx context.Context, customer string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id FROM stripe_customers WHERE customer_id = ?`, customer).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("hosted: user by stripe customer: %w", err)
	}
	return id, nil
}
