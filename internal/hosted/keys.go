package hosted

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/auth"
)

// apiKeyPrefix marks a personal API key in a bearer header.
const apiKeyPrefix = "rm_key_"

// maxKeyName bounds the name a user gives a key, in characters.
const maxKeyName = 64

var errKeyName = errors.New("hosted: key name must be 1 to 64 characters")

// CreateKey mints a personal API key for clients without OAuth. The returned
// value is the only copy: the store keeps its hash.
func (s *Server) CreateKey(ctx context.Context, userID, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxKeyName {
		return "", errKeyName
	}
	key, err := randomSecret(apiKeyPrefix)
	if err != nil {
		return "", err
	}
	if _, err := s.store.CreateAPIKey(ctx, APIKey{KeyHash: hashSecret(key), UserID: userID, Name: name}); err != nil {
		return "", err
	}
	return key, nil
}

// verifyAPIKey is the guard's path for a personal API key. A key lasts until
// it is revoked; the expiry only satisfies the middleware, as every request
// is checked against the store again.
func (s *Server) verifyAPIKey(ctx context.Context, key string) (*auth.TokenInfo, error) {
	stored, err := s.store.GetAPIKey(ctx, hashSecret(key))
	if err != nil || stored.RevokedAt != nil {
		return nil, fmt.Errorf("hosted: api key: %w", auth.ErrInvalidToken)
	}
	if err := s.store.touchAPIKey(ctx, stored.KeyHash, s.clock()); err != nil {
		return nil, err
	}
	return &auth.TokenInfo{
		Expiration: s.clock().Add(AccessLifetime),
		UserID:     stored.UserID,
		Extra:      map[string]any{"user_id": stored.UserID},
	}, nil
}

func (s *Store) touchAPIKey(ctx context.Context, keyHash string, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE key_hash = ?`,
		at.UTC().Format(time.RFC3339Nano), keyHash); err != nil {
		return fmt.Errorf("hosted: touch api key: %w", err)
	}
	return nil
}

// ListAPIKeys returns the user's keys that still work, newest first.
func (s *Store) ListAPIKeys(ctx context.Context, userID string) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT key_hash, name, created_at, last_used_at FROM api_keys
		 WHERE user_id = ? AND revoked_at IS NULL ORDER BY created_at DESC, key_hash`, userID)
	if err != nil {
		return nil, fmt.Errorf("hosted: list api keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []APIKey
	for rows.Next() {
		k := APIKey{UserID: userID}
		var created string
		var lastUsed sql.NullString
		if err := rows.Scan(&k.KeyHash, &k.Name, &created, &lastUsed); err != nil {
			return nil, fmt.Errorf("hosted: list api keys: %w", err)
		}
		k.CreatedAt = parseTime(created)
		k.LastUsedAt = scanNullTime(lastUsed)
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hosted: list api keys: %w", err)
	}
	return out, nil
}

// RevokeUserKey revokes one of the user's own keys, named by its hash. It is
// idempotent, and another user's key is left alone.
func (s *Server) RevokeUserKey(ctx context.Context, userID, keyHash string) error {
	if _, err := s.store.db.ExecContext(ctx,
		`UPDATE api_keys SET revoked_at = ? WHERE key_hash = ? AND user_id = ? AND revoked_at IS NULL`,
		s.clock().UTC().Format(time.RFC3339Nano), keyHash, userID); err != nil {
		return fmt.Errorf("hosted: revoke api key: %w", err)
	}
	return nil
}

// accountForm resolves a signed-in account form post, answering the request
// itself when there is no session or the CSRF token is not this session's.
func (s *Server) accountForm(w http.ResponseWriter, r *http.Request) (Session, bool) {
	sess, ok := s.sessionOf(r)
	if !ok {
		http.Redirect(w, r, "/signin?next="+url.QueryEscape("/apps"), http.StatusFound)
		return Session{}, false
	}
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return Session{}, false
	}
	if !validCSRF(sess, r.PostForm.Get("csrf_token")) {
		http.Error(w, "bad csrf token", http.StatusForbidden)
		return Session{}, false
	}
	return sess, true
}

// keyPage is the data of the page showing a new key, the only time it can.
type keyPage struct{ Name, Key string }

// serveKeyCreate makes a key and shows it once.
func (s *Server) serveKeyCreate(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	name := r.PostForm.Get("name")
	key, err := s.CreateKey(r.Context(), sess.UserID, name)
	switch {
	case errors.Is(err, errKeyName):
		s.writeAccount(w, r, http.StatusBadRequest, sess.UserID,
			accountPage{KeyName: name, KeyError: "Give the key a name of up to 64 characters."})
	case err != nil:
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
	default:
		s.writePage(w, http.StatusOK, "key_created", page{
			Title: "Your new API key", Nav: "account", Body: keyPage{strings.TrimSpace(name), key},
		})
	}
}

// serveKeyRevoke revokes one of the signed-in user's keys.
func (s *Server) serveKeyRevoke(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	if err := s.RevokeUserKey(r.Context(), sess.UserID, r.PostForm.Get("key_id")); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	http.Redirect(w, r, "/account", http.StatusFound)
}
