package hosted

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Firebase issuer prefix for ID tokens of a project.
const firebaseIssPrefix = "https://securetoken.google.com/"

// googleSecureTokenKeysURL serves the current Firebase signing certs.
const googleSecureTokenKeysURL = "https://www.googleapis.com/robot/v1/metadata/x509/securetoken@system.gserviceaccount.com"

// firebaseKeysTTL bounds how long fetched Google certs are reused.
const firebaseKeysTTL = time.Hour

// firebaseKeys holds fetched Google certs with their expiry.
type firebaseKeys struct {
	keys    map[string]*rsa.PublicKey
	expires time.Time
}

// firebaseMu guards the fetched key cache.
var firebaseMu sync.Mutex

// firebaseCache is the process-wide Google cert cache.
var firebaseCache firebaseKeys

// firebaseClient fetches Google certs; overridable in tests.
var firebaseClient = &http.Client{Timeout: 10 * time.Second}

// idTokenHeader is the decoded JWT header.
type idTokenHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

// idTokenClaims is the verified Firebase claim subset.
type idTokenClaims struct {
	Iss           string `json:"iss"`
	Aud           string `json:"aud"`
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Exp           int64  `json:"exp"`
	Iat           int64  `json:"iat"`
	AuthTime      int64  `json:"auth_time"`
}

// VerifyIDToken checks a Firebase RS256 ID token against the project's key
// set and returns the subject, email and email_verified claim. Tests inject
// keys through Server.firebaseKeys; production falls back to Google's
// public certs.
func (s *Server) VerifyIDToken(ctx context.Context, idToken string) (string, string, bool, error) {
	if s.firebaseProject == "" {
		return "", "", false, fmt.Errorf("hosted: firebase: project not configured")
	}
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return "", "", false, fmt.Errorf("hosted: firebase: malformed token")
	}
	var header idTokenHeader
	if err := decodeSegment(parts[0], &header); err != nil {
		return "", "", false, fmt.Errorf("hosted: firebase: bad header: %w", err)
	}
	if header.Alg != "RS256" || header.Kid == "" {
		return "", "", false, fmt.Errorf("hosted: firebase: unsupported header")
	}
	key, ok := s.firebaseKey(header.Kid)
	if !ok {
		fetched, err := s.fetchFirebaseKeys(ctx)
		if err != nil {
			return "", "", false, fmt.Errorf("hosted: firebase: unknown key")
		}
		key, ok = fetched[header.Kid]
		if !ok {
			return "", "", false, fmt.Errorf("hosted: firebase: unknown key")
		}
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", "", false, fmt.Errorf("hosted: firebase: bad signature: %w", err)
	}
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return "", "", false, fmt.Errorf("hosted: firebase: bad signature")
	}
	var claims idTokenClaims
	if err := decodeSegment(parts[1], &claims); err != nil {
		return "", "", false, fmt.Errorf("hosted: firebase: bad claims: %w", err)
	}
	if claims.Iss != firebaseIssPrefix+s.firebaseProject {
		return "", "", false, fmt.Errorf("hosted: firebase: wrong issuer")
	}
	if claims.Aud != s.firebaseProject {
		return "", "", false, fmt.Errorf("hosted: firebase: wrong audience")
	}
	if claims.Sub == "" {
		return "", "", false, fmt.Errorf("hosted: firebase: missing subject")
	}
	now := time.Now().Unix()
	if s.now != nil {
		now = s.now().Unix()
	}
	if claims.Exp <= now {
		return "", "", false, fmt.Errorf("hosted: firebase: expired token")
	}
	return claims.Sub, claims.Email, claims.EmailVerified, nil
}

// firebaseKey returns the injected test key for a key id.
func (s *Server) firebaseKey(kid string) (*rsa.PublicKey, bool) {
	key, ok := s.firebaseKeys[kid]
	return key, ok
}

// fetchFirebaseKeys returns Google's current signing certs, cached.
func (s *Server) fetchFirebaseKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	firebaseMu.Lock()
	defer firebaseMu.Unlock()
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	if now.Before(firebaseCache.expires) && len(firebaseCache.keys) > 0 {
		return firebaseCache.keys, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, googleSecureTokenKeysURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := firebaseClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hosted: firebase: keys status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var certs map[string]string
	if err := json.Unmarshal(raw, &certs); err != nil {
		return nil, err
	}
	keys := make(map[string]*rsa.PublicKey, len(certs))
	for kid, pemText := range certs {
		key, err := firebasePublicKey(pemText)
		if err != nil {
			continue
		}
		keys[kid] = key
	}
	if len(keys) == 0 {
		return nil, errors.New("hosted: firebase: no keys")
	}
	firebaseCache = firebaseKeys{keys: keys, expires: now.Add(firebaseKeysTTL)}
	return keys, nil
}

// firebasePublicKey extracts the RSA key from a PEM certificate.
func firebasePublicKey(pemText string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("hosted: firebase: bad pem")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("hosted: firebase: non-rsa cert")
	}
	return key, nil
}

// decodeSegment base64-decodes one JWT segment into value.
func decodeSegment(segment string, value any) error {
	raw, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, value)
}

// UpsertUserFromFirebase returns the users row for a verified sign-in,
// creating it on first sign-in. A returning user found by Firebase subject
// wins. Otherwise the email must be verified, so nobody can claim or
// pre-create the account of an address they don't control: an existing row
// without a subject gains this one, and an unknown address gets a new row.
// emailVerified must come from VerifyIDToken, never from the caller.
func (s *Server) UpsertUserFromFirebase(ctx context.Context, uid, email string, emailVerified bool) (User, error) {
	if uid == "" {
		return User{}, fmt.Errorf("hosted: firebase: missing subject")
	}
	if u, err := s.store.GetUserByFirebaseUID(ctx, uid); err == nil {
		return u, nil
	} else if !errors.Is(err, ErrNotFound) {
		return User{}, err
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !emailVerified {
		return User{}, fmt.Errorf("hosted: firebase: verified email required")
	}
	if u, err := s.store.GetUserByEmail(ctx, email); err == nil {
		if u.FirebaseUID != "" {
			return User{}, fmt.Errorf("hosted: firebase: email already linked")
		}
		if err := s.store.SetUserFirebaseUID(ctx, u.ID, uid); err != nil {
			return User{}, err
		}
		u.FirebaseUID = uid
		return u, nil
	} else if !errors.Is(err, ErrNotFound) {
		return User{}, err
	}
	u := User{ID: "user_" + newID(), Email: email, FirebaseUID: uid, CreatedAt: s.store.now().UTC()}
	if err := s.store.insertUser(ctx, u); err != nil {
		return User{}, fmt.Errorf("hosted: create firebase user: %w", err)
	}
	return u, nil
}

// GetUserByFirebaseUID returns the users row for a Firebase subject.
func (s *Store) GetUserByFirebaseUID(ctx context.Context, uid string) (User, error) {
	var u User
	var created, firebaseUID string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, email, firebase_uid, created_at FROM users WHERE firebase_uid = ? AND deleted_at IS NULL`,
		uid).Scan(&u.ID, &u.Email, &firebaseUID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("hosted: get user by firebase uid: %w", err)
	}
	u.FirebaseUID = firebaseUID
	u.CreatedAt = parseTime(created)
	return u, nil
}

// GetUserByEmail returns the users row for an email address.
func (s *Store) GetUserByEmail(ctx context.Context, email string) (User, error) {
	var u User
	var created, firebaseUID string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, email, firebase_uid, created_at FROM users WHERE email = ? AND deleted_at IS NULL`,
		email).Scan(&u.ID, &u.Email, &firebaseUID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("hosted: get user by email: %w", err)
	}
	u.FirebaseUID = firebaseUID
	u.CreatedAt = parseTime(created)
	return u, nil
}
