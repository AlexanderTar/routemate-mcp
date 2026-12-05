package hosted

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"time"
)

// sessionCookieName carries the sign-in session id.
const sessionCookieName = "rm_session"

// SessionLifetime bounds how long a sign-in session stays usable.
const SessionLifetime = 30 * 24 * time.Hour

// StartSession creates a fresh session for a signed-in user and sets the
// session cookie. A presented session id is retired first, so fixing a
// victim's session id before sign-in buys nothing. The cookie is
// HttpOnly, Secure and SameSite=Lax.
func (s *Server) StartSession(w http.ResponseWriter, r *http.Request, userID string) error {
	if userID == "" {
		return fmt.Errorf("hosted: session: missing user")
	}
	if old, err := r.Cookie(sessionCookieName); err == nil && old.Value != "" {
		_ = s.store.DeleteSession(r.Context(), hashSecret(old.Value))
	}
	id, _, err := s.mintSession(r.Context(), userID)
	if err != nil {
		return err
	}
	setSessionCookie(w, id, s.clock().UTC().Add(SessionLifetime))
	return nil
}

// csrfFor derives a session's CSRF token from its secret id. It stays the
// same for the session's life, so a form open in a second tab keeps working,
// and nobody without the HttpOnly cookie can compute it.
func csrfFor(sessionID string) string {
	mac := hmac.New(sha256.New, []byte(sessionID))
	mac.Write([]byte("routemate csrf"))
	return "rm_csrf_" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// mintSession stores a fresh session row and returns its id with the raw
// CSRF token. Only hashes reach the database.
func (s *Server) mintSession(ctx context.Context, userID string) (id, csrf string, err error) {
	id, err = randomSecret("rm_sess_")
	if err != nil {
		return "", "", err
	}
	csrf = csrfFor(id)
	now := s.clock().UTC()
	if err := s.store.CreateSession(ctx, Session{
		IDHash:    hashSecret(id),
		UserID:    userID,
		CSRFHash:  hashSecret(csrf),
		ExpiresAt: now.Add(SessionLifetime),
		CreatedAt: now,
	}); err != nil {
		return "", "", err
	}
	return id, csrf, nil
}

// setSessionCookie writes the session cookie with fixation-safe flags.
// MaxAge derives from the lifetime, never the wall clock, so a fake clock
// in tests (or skew in production) cannot turn it negative and delete the
// cookie on arrival.
func setSessionCookie(w http.ResponseWriter, id string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
		MaxAge:   int(SessionLifetime.Seconds()),
	})
}

// clearSessionCookie tells the browser to forget its session.
func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// sessionOf resolves the signed-in session from the session cookie. The
// legacy userOf hook stays as a fallback for non-browser callers and tests.
func (s *Server) sessionOf(r *http.Request) (Session, bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return Session{}, false
	}
	sess, err := s.store.GetSession(r.Context(), hashSecret(cookie.Value))
	if err != nil {
		return Session{}, false
	}
	if s.clock().UTC().After(sess.ExpiresAt) {
		return Session{}, false
	}
	return sess, true
}

// sessionCSRF returns the CSRF token of the request's session cookie. Call
// it only after sessionOf accepted that cookie.
func sessionCSRF(r *http.Request) string {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return ""
	}
	return csrfFor(cookie.Value)
}

// currentUser resolves the signed-in user for a request: the session
// cookie first, then the configured hook.
func (s *Server) currentUser(r *http.Request) (string, bool) {
	if sess, ok := s.sessionOf(r); ok {
		return sess.UserID, true
	}
	if s.userOf == nil {
		return "", false
	}
	return s.userOf(r)
}

// validCSRF reports whether the request carries the session's CSRF token.
func validCSRF(sess Session, token string) bool {
	if token == "" || sess.CSRFHash == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hashSecret(token)), []byte(sess.CSRFHash)) == 1
}
