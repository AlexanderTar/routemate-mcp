package hosted

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
)

// BillingHook cancels the subscription when an account is deleted.
// Production wires the Stripe billing package; tests use a fake.
type BillingHook interface {
	CancelSubscription(ctx context.Context, userID string) error
}

// ErrSubscriptionNotCancelled stops an account deletion: the account would
// go on being billed with no way to reach it.
var ErrSubscriptionNotCancelled = errors.New("hosted: the subscription could not be cancelled, so nothing was deleted: try again shortly")

// DeleteAccount cancels the subscription through the billing hook, then
// removes the user row. Sessions, grants, tokens, keys, budgets, Stripe
// state and email links are owned by the user and go with it.
func (s *Server) DeleteAccount(ctx context.Context, userID string) error {
	if userID == "" {
		return fmt.Errorf("hosted: delete account: missing user")
	}
	user, err := s.store.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	if err := s.cancelBilling(ctx, userID); err != nil {
		return fmt.Errorf("%w: %w", ErrSubscriptionNotCancelled, err)
	}
	if err := s.store.DeleteEmailLinksForEmail(ctx, user.Email); err != nil {
		return err
	}
	return s.store.DeleteUser(ctx, userID)
}

// cancelBilling stops the user being billed. Without a billing hook that is
// only possible when there is no subscription that still could be.
func (s *Server) cancelBilling(ctx context.Context, userID string) error {
	if s.billingHook != nil {
		return s.billingHook.CancelSubscription(ctx, userID)
	}
	sub, err := s.store.GetStripeSubscription(ctx, userID)
	if errors.Is(err, ErrNotFound) || err == nil && ended(sub.Status) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("hosted: this account has a subscription and Stripe is not configured: set the Stripe secret key")
}

// DeleteEmailLinksForEmail removes every sign-in link for an email.
func (s *Store) DeleteEmailLinksForEmail(ctx context.Context, email string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM email_links WHERE email = ?`, email)
	if err != nil {
		return fmt.Errorf("hosted: delete email links: %w", err)
	}
	return nil
}

// deletePage is the data of the delete confirmation.
type deletePage struct {
	Email, CSRF string
	// Apps and Keys are what goes with the account, and Ends what happens to
	// the plan.
	Apps string
	Keys int
	Ends string
	// Unconfirmed marks a post without the box ticked.
	Unconfirmed bool
}

// serveAccountDeletePage asks before deleting.
func (s *Server) serveAccountDeletePage(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionOf(r)
	if !ok {
		http.Redirect(w, r, "/signin?next="+url.QueryEscape("/account/delete"), http.StatusFound)
		return
	}
	s.writeDeletePage(w, r, http.StatusOK, sess.UserID, false)
}

func (s *Server) writeDeletePage(w http.ResponseWriter, r *http.Request, status int, userID string, unconfirmed bool) {
	var account accountPage
	body := deletePage{Unconfirmed: unconfirmed}
	err := s.fillAccount(r, userID, &account)
	if err == nil && account.Plan != nil && account.Plan.State != planNew {
		var plan planView
		plan, err = s.planOf(r.Context(), userID)
		body.Ends = "End your " + cmp.Or(plan.Plan, "complimentary") + " plan now"
		if plan.Plan != "" {
			body.Ends += ". The time left is not refunded automatically"
		}
	}
	if err != nil {
		slog.Error("delete page failed", "user", userID, "error", err)
		s.writeProblem(w, http.StatusInternalServerError, "Something went wrong", "We couldn't show this page. Try again in a moment.")
		return
	}
	var apps []string
	for _, app := range account.Apps {
		// Two registrations may share a host.
		if !slices.Contains(apps, app.Name) {
			apps = append(apps, app.Name)
		}
	}
	body.Email, body.CSRF, body.Apps, body.Keys = account.Email, account.CSRF, sentence(apps), len(account.Keys)
	title := "Delete your account"
	if unconfirmed {
		title = "Error: " + title
	}
	s.writePage(w, status, "delete", page{Title: title, Nav: "account", Body: body})
}

// serveAccountDelete deletes the signed-in user's account. The session CSRF
// and the ticked box are required; the session cookie is cleared on success.
func (s *Server) serveAccountDelete(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	if r.PostForm.Get("confirm") != "delete" {
		s.writeDeletePage(w, r, http.StatusBadRequest, sess.UserID, true)
		return
	}
	switch err := s.DeleteAccount(r.Context(), sess.UserID); {
	case errors.Is(err, ErrSubscriptionNotCancelled):
		logBilling(err, "user", sess.UserID)
		s.accountMessage(w, http.StatusBadGateway, "Your account was not deleted",
			"We could not cancel your subscription with our payment provider, so nothing was deleted. "+
				"Try again in a few minutes. You can also cancel it yourself with Manage billing on your account page first.")
		return
	case err != nil:
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	clearSessionCookie(w)
	http.Redirect(w, r, "/account/deleted", http.StatusFound)
}

func (s *Server) serveAccountDeleted(w http.ResponseWriter, _ *http.Request) {
	s.writeResult(w, http.StatusOK, "signin", result{
		Tone: "neutral", Icon: "check", Title: "Your account is deleted",
		Lede:    "Your apps are disconnected, your keys revoked, and your plan ended. Thanks for trying " + s.site().Name + ".",
		Actions: []action{{Label: "Back to the home page", URL: "/", Class: "btn--secondary"}},
	})
}
