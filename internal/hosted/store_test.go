// Package hosted holds the hosted connector: the SQLite store that owns
// the whole hosted schema, the OAuth authorization server, the /mcp
// Bearer [REDACTED] and the scrubbed request log.
package hosted

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"
)

// shaHex hashes a plaintext secret for storage. Secrets are never stored
// raw: only the hash reaches the database.
func shaHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TestMigrateFreshAndRerunThenCRUD proves the store owns the whole hosted
// schema: migrating a fresh database and re-running migration is
// idempotent, and every table supports its lifecycle.
func TestMigrateFreshAndRerunThenCRUD(t *testing.T) {
	ctx := t.Context()

	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrate fresh: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("re-run migrate: %v", err)
	}

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	user, err := s.CreateUser(ctx, "testuser@example.com")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if user.ID == "" || user.Email != "testuser@example.com" {
		t.Fatalf("bad user row: %+v", user)
	}
	got, err := s.GetUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if got.Email != user.Email {
		t.Fatalf("user mismatch: %+v vs %+v", got, user)
	}

	if err := s.CreateSession(ctx, Session{
		IDHash:    shaHex("sess-1"),
		UserID:    user.ID,
		CSRFHash:  shaHex("csrf-1"),
		ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sess, err := s.GetSession(ctx, shaHex("sess-1"))
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if sess.UserID != user.ID {
		t.Fatalf("session user mismatch: %+v", sess)
	}

	client, err := s.CreateClient(ctx, []string{"https://app.example.com/callback"})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	if client.ID == "" {
		t.Fatal("empty client id")
	}
	gotClient, err := s.GetClient(ctx, client.ID)
	if err != nil {
		t.Fatalf("get client: %v", err)
	}
	if len(gotClient.RedirectURIs) != 1 || gotClient.RedirectURIs[0] != "https://app.example.com/callback" {
		t.Fatalf("client redirect mismatch: %+v", gotClient)
	}

	grant, err := s.CreateGrant(ctx, Grant{
		CodeHash:      shaHex("code-1"),
		ClientID:      client.ID,
		UserID:        user.ID,
		RedirectURI:   "https://app.example.com/callback",
		CodeChallenge: "challenge-1",
		ExpiresAt:     now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("create grant: %v", err)
	}
	if grant.CodeHash == "code-1" {
		t.Fatal("grant stores a raw code, must store a hash")
	}
	if err := s.MarkGrantUsed(ctx, shaHex("code-1")); err != nil {
		t.Fatalf("use grant: %v", err)
	}
	used, err := s.GetGrant(ctx, shaHex("code-1"))
	if err != nil {
		t.Fatalf("get grant: %v", err)
	}
	if used.UsedAt == nil {
		t.Fatal("grant not marked used")
	}

	tok, err := s.CreateToken(ctx, Token{
		TokenHash: shaHex("access-1"),
		Kind:      TokenAccess,
		UserID:    user.ID,
		ClientID:  client.ID,
		FamilyID:  "family-1",
		ExpiresAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if tok.TokenHash == "access-1" {
		t.Fatal("token stores a raw value, must store a hash")
	}
	if err := s.RevokeToken(ctx, shaHex("access-1")); err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	revoked, err := s.GetToken(ctx, shaHex("access-1"))
	if err != nil {
		t.Fatalf("get token: %v", err)
	}
	if revoked.RevokedAt == nil {
		t.Fatal("token not marked revoked")
	}

	key, err := s.CreateAPIKey(ctx, APIKey{
		KeyHash: shaHex("key-1"),
		UserID:  user.ID,
		Name:    "test key",
	})
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	if key.KeyHash == "key-1" {
		t.Fatal("api key stores a raw value, must store a hash")
	}
	if err := s.RevokeAPIKey(ctx, shaHex("key-1")); err != nil {
		t.Fatalf("revoke api key: %v", err)
	}

	if err := s.SetBudget(ctx, Budget{UserID: user.ID, MinuteLimit: 60, DayLimit: 1000}); err != nil {
		t.Fatalf("set budget: %v", err)
	}
	budget, err := s.GetBudget(ctx, user.ID)
	if err != nil {
		t.Fatalf("get budget: %v", err)
	}
	if budget.MinuteLimit != 60 || budget.DayLimit != 1000 {
		t.Fatalf("budget mismatch: %+v", budget)
	}

	if err := s.SetStripeCustomer(ctx, user.ID, "cus_test123"); err != nil {
		t.Fatalf("set stripe customer: %v", err)
	}
	customer, err := s.GetStripeCustomer(ctx, user.ID)
	if err != nil {
		t.Fatalf("get stripe customer: %v", err)
	}
	if customer != "cus_test123" {
		t.Fatalf("customer mismatch: %q", customer)
	}
	if err := s.SetStripeSubscription(ctx, Subscription{
		UserID:         user.ID,
		SubscriptionID: "sub_test123",
		Status:         "active",
	}); err != nil {
		t.Fatalf("set stripe subscription: %v", err)
	}
	sub, err := s.GetStripeSubscription(ctx, user.ID)
	if err != nil {
		t.Fatalf("get stripe subscription: %v", err)
	}
	if sub.Status != "active" {
		t.Fatalf("subscription mismatch: %+v", sub)
	}

	if seen, err := s.SeenEvent(ctx, "evt_test123"); err != nil || seen {
		t.Fatalf("first sighting must be unseen: seen=%v err=%v", seen, err)
	}
	if err := s.MarkEventSeen(ctx, "evt_test123"); err != nil {
		t.Fatalf("mark event seen: %v", err)
	}
	if seen, err := s.SeenEvent(ctx, "evt_test123"); err != nil || !seen {
		t.Fatalf("second sighting must be seen: seen=%v err=%v", seen, err)
	}

	if err := s.SetComped(ctx, user.ID, true); err != nil {
		t.Fatalf("comp: %v", err)
	}
	if err := s.SetSuspended(ctx, user.ID, true); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if access, err := s.Access(ctx, user.ID); err != nil || !access.Comped || !access.Suspended {
		t.Fatalf("access = %+v, %v; want comped and suspended", access, err)
	}
	if err := s.SetSignUpCap(ctx, 3); err != nil {
		t.Fatalf("set cap: %v", err)
	}
	if err := s.Allow(ctx, "friend@example.com"); err != nil {
		t.Fatalf("allow: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("re-run migrate over data: %v", err)
	}
	if limit, capped, err := s.SignUpCap(ctx); err != nil || !capped || limit != 3 {
		t.Fatalf("cap = %d %v, %v; want 3", limit, capped, err)
	}
	if listed, err := s.Allowlist(ctx); err != nil || len(listed) != 1 {
		t.Fatalf("allowlist = %v, %v", listed, err)
	}

	if err := s.DeleteUser(ctx, user.ID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	for name, check := range map[string]func(context.Context) error{
		"session": func(ctx context.Context) error { _, err := s.GetSession(ctx, shaHex("sess-1")); return err },
		"token":   func(ctx context.Context) error { _, err := s.GetToken(ctx, shaHex("access-1")); return err },
		"api key": func(ctx context.Context) error { _, err := s.GetAPIKey(ctx, shaHex("key-1")); return err },
		"budget":  func(ctx context.Context) error { _, err := s.GetBudget(ctx, user.ID); return err },
	} {
		if err := check(ctx); err != ErrNotFound {
			t.Fatalf("user %s survives user delete: err=%v", name, err)
		}
	}
}
