package hosted

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t.UTC()
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func scanNullTime(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t := parseTime(ns.String)
	return &t
}

// CreateUser inserts a users row with a generated id, or returns
// ErrSignUpClosed.
func (s *Store) CreateUser(ctx context.Context, email string) (User, error) {
	u := User{ID: "user_" + newID(), Email: email, CreatedAt: s.now().UTC()}
	if err := s.insertUser(ctx, u); err != nil {
		return User{}, fmt.Errorf("hosted: create user: %w", err)
	}
	return u, nil
}

// GetUser returns the users row for id.
func (s *Store) GetUser(ctx context.Context, id string) (User, error) {
	var u User
	var created string
	var firebaseUID string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, email, firebase_uid, created_at FROM users WHERE id = ? AND deleted_at IS NULL`,
		id).Scan(&u.ID, &u.Email, &firebaseUID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("hosted: get user: %w", err)
	}
	u.FirebaseUID = firebaseUID
	u.CreatedAt = parseTime(created)
	return u, nil
}

// SetUserFirebaseUID records the Firebase subject for a user.
func (s *Store) SetUserFirebaseUID(ctx context.Context, id, uid string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET firebase_uid = ? WHERE id = ?`, uid, id)
	if err != nil {
		return fmt.Errorf("hosted: set firebase uid: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("hosted: set firebase uid: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteUser removes the users row for id.
func (s *Store) DeleteUser(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("hosted: delete user: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("hosted: delete user: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateSession inserts a sessions row.
func (s *Store) CreateSession(ctx context.Context, sess Session) error {
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = s.now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (id_hash, user_id, csrf_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`,
		sess.IDHash, sess.UserID, sess.CSRFHash,
		sess.ExpiresAt.UTC().Format(time.RFC3339Nano),
		sess.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("hosted: create session: %w", err)
	}
	return nil
}

// GetSession returns the sessions row for a session id hash.
func (s *Store) GetSession(ctx context.Context, idHash string) (Session, error) {
	var sess Session
	var expires, created string
	var csrf string
	err := s.db.QueryRowContext(ctx,
		`SELECT id_hash, user_id, csrf_hash, expires_at, created_at FROM sessions WHERE id_hash = ?`,
		idHash).Scan(&sess.IDHash, &sess.UserID, &csrf, &expires, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, fmt.Errorf("hosted: get session: %w", err)
	}
	sess.CSRFHash = csrf
	sess.ExpiresAt = parseTime(expires)
	sess.CreatedAt = parseTime(created)
	return sess, nil
}

// DeleteSession removes the sessions row for a session id hash.
func (s *Store) DeleteSession(ctx context.Context, idHash string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id_hash = ?`, idHash)
	if err != nil {
		return fmt.Errorf("hosted: delete session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("hosted: delete session: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateClient registers an OAuth client with exact redirect URIs.
func (s *Store) CreateClient(ctx context.Context, redirectURIs []string) (Client, error) {
	raw, err := json.Marshal(redirectURIs)
	if err != nil {
		return Client{}, fmt.Errorf("hosted: create client: %w", err)
	}
	c := Client{ID: "client_" + newID(), RedirectURIs: redirectURIs, CreatedAt: s.now().UTC()}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO oauth_clients (client_id, redirect_uris, created_at) VALUES (?, ?, ?)`,
		c.ID, string(raw), c.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return Client{}, fmt.Errorf("hosted: create client: %w", err)
	}
	return c, nil
}

// GetClient returns the OAuth client row for id.
func (s *Store) GetClient(ctx context.Context, id string) (Client, error) {
	var c Client
	var raw, created string
	err := s.db.QueryRowContext(ctx,
		`SELECT client_id, name, redirect_uris, created_at FROM oauth_clients WHERE client_id = ?`,
		id).Scan(&c.ID, &c.Name, &raw, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Client{}, ErrNotFound
	}
	if err != nil {
		return Client{}, fmt.Errorf("hosted: get client: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), &c.RedirectURIs); err != nil {
		return Client{}, fmt.Errorf("hosted: get client: %w", err)
	}
	c.CreatedAt = parseTime(created)
	return c, nil
}

// CreateGrant stores an authorization code grant by code hash.
func (s *Store) CreateGrant(ctx context.Context, g Grant) (Grant, error) {
	if g.CreatedAt.IsZero() {
		g.CreatedAt = s.now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO oauth_grants (code_hash, client_id, user_id, redirect_uri, code_challenge, family_id, expires_at, used_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?)`,
		g.CodeHash, g.ClientID, g.UserID, g.RedirectURI, g.CodeChallenge, g.FamilyID,
		g.ExpiresAt.UTC().Format(time.RFC3339Nano),
		g.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return Grant{}, fmt.Errorf("hosted: create grant: %w", err)
	}
	return g, nil
}

// GetGrant returns the grant row for a code hash.
func (s *Store) GetGrant(ctx context.Context, codeHash string) (Grant, error) {
	var g Grant
	var expires, created string
	var used sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT code_hash, client_id, user_id, redirect_uri, code_challenge, family_id, expires_at, used_at, created_at
		 FROM oauth_grants WHERE code_hash = ?`,
		codeHash).Scan(&g.CodeHash, &g.ClientID, &g.UserID, &g.RedirectURI,
		&g.CodeChallenge, &g.FamilyID, &expires, &used, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, fmt.Errorf("hosted: get grant: %w", err)
	}
	g.ExpiresAt = parseTime(expires)
	g.UsedAt = scanNullTime(used)
	g.CreatedAt = parseTime(created)
	return g, nil
}

// ConsumeGrant marks a grant used and records the token family its exchange
// minted, atomically: only the first exchange wins.
func (s *Store) ConsumeGrant(ctx context.Context, codeHash, familyID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE oauth_grants SET used_at = ?, family_id = ? WHERE code_hash = ? AND used_at IS NULL`,
		s.now().UTC().Format(time.RFC3339Nano), familyID, codeHash)
	if err != nil {
		return fmt.Errorf("hosted: use grant: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("hosted: use grant: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkGrantUsed marks a grant consumed so a code cannot be replayed.
func (s *Store) MarkGrantUsed(ctx context.Context, codeHash string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE oauth_grants SET used_at = ? WHERE code_hash = ? AND used_at IS NULL`,
		s.now().UTC().Format(time.RFC3339Nano), codeHash)
	if err != nil {
		return fmt.Errorf("hosted: use grant: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("hosted: use grant: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateToken stores an access or refresh token by hash.
func (s *Store) CreateToken(ctx context.Context, tok Token) (Token, error) {
	if tok.CreatedAt.IsZero() {
		tok.CreatedAt = s.now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO oauth_tokens (token_hash, kind, user_id, client_id, family_id, expires_at, revoked_at, replaced_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, NULL, '', ?)`,
		tok.TokenHash, tok.Kind, tok.UserID, tok.ClientID, tok.FamilyID,
		tok.ExpiresAt.UTC().Format(time.RFC3339Nano),
		tok.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return Token{}, fmt.Errorf("hosted: create token: %w", err)
	}
	return tok, nil
}

// GetToken returns the token row for a token hash.
func (s *Store) GetToken(ctx context.Context, tokenHash string) (Token, error) {
	var tok Token
	var expires, created string
	var revoked sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT token_hash, kind, user_id, client_id, family_id, expires_at, revoked_at, replaced_by, created_at
		 FROM oauth_tokens WHERE token_hash = ?`,
		tokenHash).Scan(&tok.TokenHash, &tok.Kind, &tok.UserID, &tok.ClientID,
		&tok.FamilyID, &expires, &revoked, &tok.ReplacedBy, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	if err != nil {
		return Token{}, fmt.Errorf("hosted: get token: %w", err)
	}
	tok.ExpiresAt = parseTime(expires)
	tok.RevokedAt = scanNullTime(revoked)
	tok.CreatedAt = parseTime(created)
	return tok, nil
}

// RevokeToken marks one token revoked.
func (s *Store) RevokeToken(ctx context.Context, tokenHash string) error {
	return s.revokeToken(ctx, tokenHash, "")
}

func (s *Store) revokeToken(ctx context.Context, tokenHash, replacedBy string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE oauth_tokens SET revoked_at = ?, replaced_by = ? WHERE token_hash = ? AND revoked_at IS NULL`,
		s.now().UTC().Format(time.RFC3339Nano), replacedBy, tokenHash)
	if err != nil {
		return fmt.Errorf("hosted: revoke token: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("hosted: revoke token: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RevokeFamily marks every token in a refresh family revoked, which is the
// reuse-detection response: a replayed refresh token burns the family.
func (s *Store) RevokeFamily(ctx context.Context, familyID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE oauth_tokens SET revoked_at = ? WHERE family_id = ? AND revoked_at IS NULL`,
		s.now().UTC().Format(time.RFC3339Nano), familyID)
	if err != nil {
		return fmt.Errorf("hosted: revoke family: %w", err)
	}
	return nil
}

// CreateAPIKey stores a personal API key by hash.
func (s *Store) CreateAPIKey(ctx context.Context, key APIKey) (APIKey, error) {
	if key.CreatedAt.IsZero() {
		key.CreatedAt = s.now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO api_keys (key_hash, user_id, name, created_at) VALUES (?, ?, ?, ?)`,
		key.KeyHash, key.UserID, key.Name, key.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return APIKey{}, fmt.Errorf("hosted: create api key: %w", err)
	}
	return key, nil
}

// GetAPIKey returns the API key row for a key hash.
func (s *Store) GetAPIKey(ctx context.Context, keyHash string) (APIKey, error) {
	var k APIKey
	var created string
	var revoked, lastUsed sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT key_hash, user_id, name, created_at, revoked_at, last_used_at FROM api_keys WHERE key_hash = ?`,
		keyHash).Scan(&k.KeyHash, &k.UserID, &k.Name, &created, &revoked, &lastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return APIKey{}, ErrNotFound
	}
	if err != nil {
		return APIKey{}, fmt.Errorf("hosted: get api key: %w", err)
	}
	k.CreatedAt = parseTime(created)
	k.RevokedAt = scanNullTime(revoked)
	k.LastUsedAt = scanNullTime(lastUsed)
	return k, nil
}

// RevokeAPIKey marks a personal API key revoked.
func (s *Store) RevokeAPIKey(ctx context.Context, keyHash string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE api_keys SET revoked_at = ? WHERE key_hash = ? AND revoked_at IS NULL`,
		s.now().UTC().Format(time.RFC3339Nano), keyHash)
	if err != nil {
		return fmt.Errorf("hosted: revoke api key: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("hosted: revoke api key: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetBudget upserts the per-user upstream call budget.
func (s *Store) SetBudget(ctx context.Context, b Budget) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO budgets (user_id, minute_limit, day_limit, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (user_id) DO UPDATE SET minute_limit = excluded.minute_limit,
		 day_limit = excluded.day_limit, updated_at = excluded.updated_at`,
		b.UserID, b.MinuteLimit, b.DayLimit, s.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("hosted: set budget: %w", err)
	}
	return nil
}

// GetBudget returns the per-user budget, or ErrNotFound when unset.
func (s *Store) GetBudget(ctx context.Context, userID string) (Budget, error) {
	var b Budget
	var updated string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, minute_limit, day_limit, updated_at FROM budgets WHERE user_id = ?`,
		userID).Scan(&b.UserID, &b.MinuteLimit, &b.DayLimit, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Budget{}, ErrNotFound
	}
	if err != nil {
		return Budget{}, fmt.Errorf("hosted: get budget: %w", err)
	}
	b.UpdatedAt = parseTime(updated)
	return b, nil
}

// SetStripeCustomer upserts the Stripe customer id for a user.
func (s *Store) SetStripeCustomer(ctx context.Context, userID, customerID string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO stripe_customers (user_id, customer_id) VALUES (?, ?)
		 ON CONFLICT (user_id) DO UPDATE SET customer_id = excluded.customer_id`,
		userID, customerID)
	if err != nil {
		return fmt.Errorf("hosted: set stripe customer: %w", err)
	}
	return nil
}

// GetStripeCustomer returns the Stripe customer id for a user.
func (s *Store) GetStripeCustomer(ctx context.Context, userID string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT customer_id FROM stripe_customers WHERE user_id = ?`, userID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("hosted: get stripe customer: %w", err)
	}
	return id, nil
}

// SetStripeSubscription upserts the cached Stripe subscription state.
func (s *Store) SetStripeSubscription(ctx context.Context, sub Subscription) error {
	return s.setStripeSubscription(ctx, s.db, sub)
}

// execer is the database or one of its transactions.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Store) setStripeSubscription(ctx context.Context, db execer, sub Subscription) error {
	_, err := db.ExecContext(ctx,
		`INSERT INTO stripe_subscriptions (user_id, subscription_id, status, current_period_end, plan, cancel_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (user_id) DO UPDATE SET subscription_id = excluded.subscription_id,
		 status = excluded.status, current_period_end = excluded.current_period_end,
		 plan = excluded.plan, cancel_at = excluded.cancel_at, updated_at = excluded.updated_at`,
		sub.UserID, sub.SubscriptionID, sub.Status, nullTime(sub.CurrentPeriodEnd), sub.Plan, nullTime(sub.CancelAt),
		s.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("hosted: set stripe subscription: %w", err)
	}
	return nil
}

// GetStripeSubscription returns the cached Stripe subscription state.
func (s *Store) GetStripeSubscription(ctx context.Context, userID string) (Subscription, error) {
	var sub Subscription
	var end, cancelAt sql.NullString
	var updated string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, subscription_id, status, current_period_end, plan, cancel_at, updated_at
		 FROM stripe_subscriptions WHERE user_id = ?`,
		userID).Scan(&sub.UserID, &sub.SubscriptionID, &sub.Status, &end, &sub.Plan, &cancelAt, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Subscription{}, ErrNotFound
	}
	if err != nil {
		return Subscription{}, fmt.Errorf("hosted: get stripe subscription: %w", err)
	}
	sub.CurrentPeriodEnd = scanNullTime(end)
	sub.CancelAt = scanNullTime(cancelAt)
	sub.UpdatedAt = parseTime(updated)
	return sub, nil
}

// SeenEvent reports whether a webhook event id was already processed.
func (s *Store) SeenEvent(ctx context.Context, eventID string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM processed_events WHERE event_id = ?`, eventID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("hosted: seen event: %w", err)
	}
	return true, nil
}

// MarkEventSeen records a webhook event id as processed (idempotent).
func (s *Store) MarkEventSeen(ctx context.Context, eventID string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO processed_events (event_id, created_at) VALUES (?, ?)
		 ON CONFLICT (event_id) DO NOTHING`,
		eventID, s.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("hosted: mark event seen: %w", err)
	}
	return nil
}
