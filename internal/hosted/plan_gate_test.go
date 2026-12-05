package hosted

import (
	"strings"
	"testing"
)

// With billing on, tools/call needs an active or past_due subscription or
// complimentary access, and the refusal sends the agent to the account page.
// Listing tools needs no plan.
func TestPlanGate(t *testing.T) {
	srv, _ := billingServer(t)
	b := newPayer(t, srv, "agent@example.com")
	key, err := srv.CreateKey(t.Context(), b.user.ID, "agent")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	client := budgetedClient(srv)
	server := probeServer(client)
	server.AddReceivingMiddleware(srv.ToolCalls())
	session := hostedSession(t, srv, server, key)

	if tools, err := session.ListTools(t.Context(), nil); err != nil || len(tools.Tools) != 1 {
		t.Fatalf("tools/list without a plan = %v, %v", tools, err)
	}
	line := 0
	call := func(name string, allowed bool) {
		t.Helper()
		line++
		before := client.CallerCounts()[b.user.ID]
		text, isError := probe(t, session, strings.Repeat("x", line))
		reached := client.CallerCounts()[b.user.ID] > before
		if isError == allowed || reached != allowed {
			t.Errorf("%s: error %v, reached upstream %v (%s), want allowed %v", name, isError, reached, text, allowed)
		}
		if !allowed && !strings.Contains(text, "https://routemate.city/account") {
			t.Errorf("%s: refusal %q does not link the account page", name, text)
		}
	}

	call("no plan", false)
	for _, tc := range []struct {
		status  string
		allowed bool
	}{
		{"active", true},
		{"past_due", true},
		{"canceled", false},
		{"unpaid", false},
		{"incomplete", false},
		{"incomplete_expired", false},
		{"paused", false},
		{"trialing", false},
	} {
		b.plan(t, "cus_agent", "sub_agent", tc.status)
		call(tc.status, tc.allowed)
	}

	if err := srv.store.SetComped(t.Context(), b.user.ID, true); err != nil {
		t.Fatal(err)
	}
	call("comped without a subscription that pays", true)

	if err := srv.store.SetSuspended(t.Context(), b.user.ID, true); err != nil {
		t.Fatal(err)
	}
	before := client.CallerCounts()[b.user.ID]
	if text, isError := probe(t, session, "suspended"); !isError || client.CallerCounts()[b.user.ID] != before {
		t.Errorf("suspended and comped: error %v %q, want refused", isError, text)
	}
}

// A server without Stripe settings sells nothing, so it gates nothing.
func TestNoBillingNoPlanGate(t *testing.T) {
	srv, user, _ := newTestServer(t)
	key, err := srv.CreateKey(t.Context(), user.ID, "agent")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	server := probeServer(budgetedClient(srv))
	server.AddReceivingMiddleware(srv.ToolCalls())
	if text, isError := probe(t, hostedSession(t, srv, server, key), "victoria"); isError {
		t.Fatalf("self-hosted tool call refused: %s", text)
	}
}
