package hosted

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"time"

	jsonv2 "encoding/json/v2"
)

// Token lifetimes.
const (
	AccessLifetime  = time.Hour
	RefreshLifetime = 30 * 24 * time.Hour
)

// s256 hashes a PKCE verifier the way RFC 7636 requires.
func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// tokenPair is one minted access + refresh pair in the clear. Callers
// return these to the client once; only hashes reach the store.
type tokenPair struct {
	access  string
	refresh string
}

// mintPair creates an access and refresh token sharing one family.
func (s *Server) mintPair(ctx context.Context, userID, clientID, family string, now time.Time) (tokenPair, error) {
	access, err := randomSecret("rm_at_")
	if err != nil {
		return tokenPair{}, err
	}
	refresh, err := randomSecret("rm_rt_")
	if err != nil {
		return tokenPair{}, err
	}
	for _, tok := range []Token{
		{TokenHash: hashSecret(access), Kind: TokenAccess, UserID: userID, ClientID: clientID, FamilyID: family, ExpiresAt: now.Add(AccessLifetime), CreatedAt: now},
		{TokenHash: hashSecret(refresh), Kind: TokenRefresh, UserID: userID, ClientID: clientID, FamilyID: family, ExpiresAt: now.Add(RefreshLifetime), CreatedAt: now},
	} {
		if _, err := s.store.CreateToken(ctx, tok); err != nil {
			return tokenPair{}, fmt.Errorf("hosted: mint: %w", err)
		}
	}
	return tokenPair{access: access, refresh: refresh}, nil
}

// Exchange swaps a single-use code plus verifier for a token pair. The
// grant is consumed atomically with its new family, so a code can never be
// replayed: a replayed code burns the family its first exchange minted.
func (s *Server) Exchange(ctx context.Context, code, verifier, clientID, redirectURI string) (tokenPair, error) {
	grant, err := s.store.GetGrant(ctx, hashSecret(code))
	if err != nil {
		return tokenPair{}, fmt.Errorf("hosted: exchange: invalid code")
	}
	now := s.clock().UTC()
	switch {
	case now.After(grant.ExpiresAt):
		return tokenPair{}, fmt.Errorf("hosted: exchange: invalid code")
	case grant.UsedAt != nil:
		if grant.FamilyID != "" {
			_ = s.store.RevokeFamily(ctx, grant.FamilyID)
		}
		return tokenPair{}, fmt.Errorf("hosted: exchange: invalid code")
	case grant.ClientID != clientID || grant.RedirectURI != redirectURI:
		return tokenPair{}, fmt.Errorf("hosted: exchange: client mismatch")
	case !validChallenge(verifier) || s256(verifier) != grant.CodeChallenge:
		return tokenPair{}, fmt.Errorf("hosted: exchange: pkce failed")
	}
	family := "family_" + newID()
	if err := s.store.ConsumeGrant(ctx, grant.CodeHash, family); err != nil {
		if replayed, gerr := s.store.GetGrant(ctx, grant.CodeHash); gerr == nil && replayed.FamilyID != "" {
			_ = s.store.RevokeFamily(ctx, replayed.FamilyID)
		} else if gerr == nil && replayed.UsedAt != nil && grant.FamilyID != "" {
			_ = s.store.RevokeFamily(ctx, grant.FamilyID)
		}
		return tokenPair{}, fmt.Errorf("hosted: exchange: invalid code")
	}
	pair, err := s.mintPair(ctx, grant.UserID, grant.ClientID, family, now)
	if err != nil {
		return tokenPair{}, err
	}
	return pair, nil
}

// Refresh rotates a refresh token: the presented token is retired first and
// the new pair is minted only on success, in one transaction, so concurrent
// refreshes cannot orphan live tokens. Presenting an already-rotated token
// is reuse, so the whole family is revoked and the refresh fails.
func (s *Server) Refresh(ctx context.Context, refreshToken, clientID string) (tokenPair, error) {
	stored, err := s.store.GetToken(ctx, hashSecret(refreshToken))
	if err != nil {
		return tokenPair{}, fmt.Errorf("hosted: refresh: invalid grant")
	}
	now := s.clock().UTC()
	switch {
	case stored.Kind != TokenRefresh || stored.ClientID != clientID:
		return tokenPair{}, fmt.Errorf("hosted: refresh: invalid grant")
	case now.After(stored.ExpiresAt):
		return tokenPair{}, fmt.Errorf("hosted: refresh: invalid grant")
	case stored.RevokedAt != nil && stored.ReplacedBy != "":
		if err := s.store.RevokeFamily(ctx, stored.FamilyID); err != nil {
			return tokenPair{}, fmt.Errorf("hosted: refresh: %w", err)
		}
		return tokenPair{}, fmt.Errorf("hosted: refresh: reuse detected")
	case stored.RevokedAt != nil:
		return tokenPair{}, fmt.Errorf("hosted: refresh: invalid grant")
	}
	access, err := randomSecret("rm_at_")
	if err != nil {
		return tokenPair{}, err
	}
	refresh, err := randomSecret("rm_rt_")
	if err != nil {
		return tokenPair{}, err
	}
	pair := tokenPair{access: access, refresh: refresh}
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return tokenPair{}, fmt.Errorf("hosted: refresh: %w", err)
	}
	rollback := func() { _ = tx.Rollback() }
	res, err := tx.ExecContext(ctx,
		`UPDATE oauth_tokens SET revoked_at = ?, replaced_by = ? WHERE token_hash = ? AND revoked_at IS NULL`,
		now.Format(time.RFC3339Nano), hashSecret(refresh), stored.TokenHash)
	if err != nil {
		rollback()
		return tokenPair{}, fmt.Errorf("hosted: refresh: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		rollback()
		return tokenPair{}, fmt.Errorf("hosted: refresh: %w", err)
	}
	if n == 0 {
		rollback()
		cur, gerr := s.store.GetToken(ctx, stored.TokenHash)
		if gerr == nil && cur.ReplacedBy != "" {
			_ = s.store.RevokeFamily(ctx, cur.FamilyID)
			return tokenPair{}, fmt.Errorf("hosted: refresh: reuse detected")
		}
		return tokenPair{}, fmt.Errorf("hosted: refresh: invalid grant")
	}
	for _, tok := range []Token{
		{TokenHash: hashSecret(access), Kind: TokenAccess, UserID: stored.UserID, ClientID: stored.ClientID, FamilyID: stored.FamilyID, ExpiresAt: now.Add(AccessLifetime), CreatedAt: now},
		{TokenHash: hashSecret(refresh), Kind: TokenRefresh, UserID: stored.UserID, ClientID: stored.ClientID, FamilyID: stored.FamilyID, ExpiresAt: now.Add(RefreshLifetime), CreatedAt: now},
	} {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO oauth_tokens (token_hash, kind, user_id, client_id, family_id, expires_at, revoked_at, replaced_by, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, NULL, '', ?)`,
			tok.TokenHash, tok.Kind, tok.UserID, tok.ClientID, tok.FamilyID,
			tok.ExpiresAt.Format(time.RFC3339Nano),
			tok.CreatedAt.Format(time.RFC3339Nano)); err != nil {
			rollback()
			return tokenPair{}, fmt.Errorf("hosted: refresh mint: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return tokenPair{}, fmt.Errorf("hosted: refresh: %w", err)
	}
	return pair, nil
}

// Revoke invalidates one token. Revoking a refresh token retires its
// whole family; unknown tokens are accepted silently per RFC 7009.
func (s *Server) Revoke(ctx context.Context, token string) error {
	stored, err := s.store.GetToken(ctx, hashSecret(token))
	if errors.Is(err, ErrNotFound) {
		if keyErr := s.store.RevokeAPIKey(ctx, hashSecret(token)); errors.Is(keyErr, ErrNotFound) {
			return nil
		} else if keyErr != nil {
			return fmt.Errorf("hosted: revoke: %w", keyErr)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("hosted: revoke: %w", err)
	}
	if stored.Kind == TokenRefresh {
		return s.store.RevokeFamily(ctx, stored.FamilyID)
	}
	if err := s.store.RevokeToken(ctx, stored.TokenHash); errors.Is(err, ErrNotFound) {
		return nil
	} else if err != nil {
		return fmt.Errorf("hosted: revoke: %w", err)
	}
	return nil
}

// tokenJSON is the token endpoint response body.
type tokenJSON struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func writeTokenPair(w http.ResponseWriter, pair tokenPair) {
	noStore(w)
	w.Header().Set("Content-Type", "application/json")
	_ = jsonv2.MarshalWrite(w, tokenJSON{
		AccessToken:  pair.access,
		RefreshToken: pair.refresh,
		TokenType:    "Bearer",
		ExpiresIn:    int(AccessLifetime.Seconds()),
	})
}

// writeOAuthError answers an RFC 6749 JSON error, never cached.
func writeOAuthError(w http.ResponseWriter, status int, code string) {
	noStore(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = jsonv2.MarshalWrite(w, map[string]string{"error": code})
}

func (s *Server) serveToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		pair, err := s.Exchange(r.Context(), r.Form.Get("code"),
			r.Form.Get("code_verifier"), r.Form.Get("client_id"), r.Form.Get("redirect_uri"))
		if err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		writeTokenPair(w, pair)
	case "refresh_token":
		pair, err := s.Refresh(r.Context(), r.Form.Get("refresh_token"), r.Form.Get("client_id"))
		if err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		writeTokenPair(w, pair)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type")
	}
}

func (s *Server) serveRevoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	_ = s.Revoke(r.Context(), r.Form.Get("token"))
	w.WriteHeader(http.StatusOK)
}
