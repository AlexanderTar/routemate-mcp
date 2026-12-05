package hosted

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"
)

// GrantInfo is one connected app row for the account page: the client, its
// host, whether it holds a live token, when it first connected and its most
// recent token mint.
type GrantInfo struct {
	ClientID    string
	Name        string
	Host        string
	Connected   bool
	ConnectedAt time.Time
	LastUsed    time.Time
}

// ListGrants returns the user's connected apps: every client holding at
// least one of the user's tokens, with liveness from unrevoked,
// unexpired tokens. LastUsed is the client's most recent token mint.
// ponytail: ConnectedAt is the first token ever minted for the client, so it
// keeps the original date across a revoke and reconnect; scope it to live
// families if that ever matters.
func (s *Server) ListGrants(ctx context.Context, userID string) ([]GrantInfo, error) {
	now := s.clock().UTC().Format(time.RFC3339Nano)
	rows, err := s.store.db.QueryContext(ctx,
		`SELECT t.client_id, c.name, c.redirect_uris,
			MIN(t.created_at), MAX(t.created_at),
			SUM(CASE WHEN t.revoked_at IS NULL AND t.expires_at > ? THEN 1 ELSE 0 END)
		 FROM oauth_tokens t JOIN oauth_clients c ON c.client_id = t.client_id
		 WHERE t.user_id = ? GROUP BY t.client_id ORDER BY t.client_id`,
		now, userID)
	if err != nil {
		return nil, fmt.Errorf("hosted: list grants: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []GrantInfo
	for rows.Next() {
		var info GrantInfo
		var name, rawRedirects, first, last string
		var live int
		if err := rows.Scan(&info.ClientID, &name, &rawRedirects, &first, &last, &live); err != nil {
			return nil, fmt.Errorf("hosted: list grants: %w", err)
		}
		info.Name = name
		info.Host = grantHost(rawRedirects)
		info.Connected = live > 0
		info.ConnectedAt = parseTime(first)
		info.LastUsed = parseTime(last)
		out = append(out, info)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hosted: list grants: %w", err)
	}
	return out, nil
}

// grantHost returns the host of the first registered redirect URI.
func grantHost(rawRedirects string) string {
	var uris []string
	if err := json.Unmarshal([]byte(rawRedirects), &uris); err != nil {
		return ""
	}
	return hostOf(uris)
}

// RevokeClient revokes every token a user's client holds and spends its
// unexchanged codes, so the client is cut off at once. It is idempotent.
func (s *Server) RevokeClient(ctx context.Context, userID, clientID string) error {
	now := s.store.now().UTC().Format(time.RFC3339Nano)
	for _, query := range []string{
		`UPDATE oauth_grants SET used_at = ? WHERE user_id = ? AND client_id = ? AND used_at IS NULL`,
		`UPDATE oauth_tokens SET revoked_at = ? WHERE user_id = ? AND client_id = ? AND revoked_at IS NULL`,
	} {
		if _, err := s.store.db.ExecContext(ctx, query, now, userID, clientID); err != nil {
			return fmt.Errorf("hosted: revoke client: %w", err)
		}
	}
	return nil
}

// SetClientName records a client's display name.
func (s *Store) SetClientName(ctx context.Context, id, name string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE oauth_clients SET name = ? WHERE client_id = ?`, name, id)
	if err != nil {
		return fmt.Errorf("hosted: set client name: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("hosted: set client name: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// accountPage is the data of the account page.
type accountPage struct {
	Email, CSRF string
	// Revoked names the app just disconnected.
	Revoked string
	// Plan is nil without billing.
	Plan *planCard
	Apps []accountRow
	Keys []accountRow
	// KeyName and KeyError are a refused key name.
	KeyName, KeyError string
	// Selected is the plan picked on the home page.
	Selected string
}

// accountRow is one connected app or API key. Claim is the name an app gives
// itself.
type accountRow struct{ ID, Name, Claim, Initial, Meta string }

// planCard is the account page's plan section, in words.
type planCard struct{ State, Label, DateLabel, Date string }

// serveApps renders the account page.
func (s *Server) serveApps(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionOf(r)
	if !ok {
		http.Redirect(w, r, "/signin?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	s.writeAccount(w, r, http.StatusOK, sess.UserID, accountPage{Selected: r.URL.Query().Get("plan")})
}

// writeAccount renders the account page: body's one-off fields plus the
// user's plan, connected apps and API keys. The request must carry the
// session.
func (s *Server) writeAccount(w http.ResponseWriter, r *http.Request, status int, userID string, body accountPage) {
	if err := s.fillAccount(r, userID, &body); err != nil {
		slog.Error("account page failed", "user", userID, "error", err)
		s.writeProblem(w, http.StatusInternalServerError, "Something went wrong", "We couldn't show your account. Try again in a moment.")
		return
	}
	title := "Your account"
	if body.KeyError != "" {
		title = "Error: " + title
	}
	s.writePage(w, status, "account", page{Title: title, Layout: "narrow", Nav: "account", Body: body})
}

func (s *Server) fillAccount(r *http.Request, userID string, body *accountPage) error {
	user, err := s.store.GetUser(r.Context(), userID)
	if err != nil {
		return err
	}
	body.Email, body.CSRF = user.Email, sessionCSRF(r)
	grants, err := s.ListGrants(r.Context(), userID)
	if err != nil {
		return err
	}
	revoked := r.URL.Query().Get("revoked")
	// The first app connected is listed first.
	slices.SortStableFunc(grants, func(a, b GrantInfo) int { return a.ConnectedAt.Compare(b.ConnectedAt) })
	for _, grant := range grants {
		host, initial, _ := appHost(grant.ClientID, grant.Host)
		if !grant.Connected {
			// Only an app this account really had is reported as gone.
			if grant.ClientID == revoked {
				body.Revoked = host
			}
			continue
		}
		body.Apps = append(body.Apps, accountRow{
			ID: grant.ClientID, Name: host, Claim: grant.Name, Initial: initial,
			Meta: "connected " + shortDate(grant.ConnectedAt) + " · last used " + s.recently(grant.LastUsed),
		})
	}
	keys, err := s.store.ListAPIKeys(r.Context(), userID)
	if err != nil {
		return err
	}
	for _, key := range keys {
		used := "never used"
		if key.LastUsedAt != nil {
			used = "last used " + s.recently(*key.LastUsedAt)
		}
		body.Keys = append(body.Keys, accountRow{
			ID: key.KeyHash, Name: key.Name,
			Meta: "created " + shortDate(key.CreatedAt) + " · " + used,
		})
	}
	if s.billing == nil {
		return nil
	}
	plan, err := s.planOf(r.Context(), userID)
	if err != nil {
		return err
	}
	body.Plan = s.planCardOf(plan)
	return nil
}

// serveAppsRevoke revokes one connected app. The session CSRF is required.
func (s *Server) serveAppsRevoke(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	client := r.PostForm.Get("client_id")
	if err := s.RevokeClient(r.Context(), sess.UserID, client); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	http.Redirect(w, r, "/account?revoked="+url.QueryEscape(client), http.StatusFound)
}

// serveSignOut ends this browser's session.
func (s *Server) serveSignOut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.accountForm(w, r); !ok {
		return
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err == nil {
		err = s.store.DeleteSession(r.Context(), hashSecret(cookie.Value))
	}
	if err != nil {
		s.writeProblem(w, http.StatusInternalServerError, "You are still signed in", "We couldn't sign you out. Try again in a moment.")
		return
	}
	clearSessionCookie(w)
	http.Redirect(w, r, "/signin", http.StatusSeeOther)
}
