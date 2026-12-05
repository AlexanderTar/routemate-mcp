package hosted

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// mintFirebaseToken signs a Firebase-style RS256 ID token with the test
// key. Test helper only; production verifies against Google's key set.
func mintFirebaseToken(t *testing.T, key *rsa.PrivateKey, kid, project, aud, uid, email string, verified bool, now, exp time.Time) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"})
	if err != nil {
		t.Fatalf("header: %v", err)
	}
	payload, err := json.Marshal(map[string]any{
		"iss":            "https://securetoken.google.com/" + project,
		"aud":            aud,
		"sub":            uid,
		"email":          email,
		"email_verified": verified,
		"iat":            now.Unix(),
		"auth_time":      now.Unix(),
		"exp":            exp.Unix(),
		"firebase":       map[string]any{"identities": map[string]any{}, "sign_in_provider": "test"},
	})
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	enc := base64.RawURLEncoding
	unsigned := enc.EncodeToString(header) + "." + enc.EncodeToString(payload)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return unsigned + "." + enc.EncodeToString(sig)
}

// Unit 1 red: Firebase ID-token verification against a fake key set.
// Valid tokens verify; expired and wrong-audience tokens are refused;
// verified sign-in creates the users row (first sign-in) and reuses it.
func TestFirebaseIDTokenVerify(t *testing.T) {
	srv, _, _ := newTestServer(t)
	fixed := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	srv.store.now = func() time.Time { return fixed }
	srv.now = func() time.Time { return fixed }

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate other key: %v", err)
	}
	srv.firebaseKeys = map[string]*rsa.PublicKey{"testkid": &key.PublicKey}
	srv.firebaseProject = "routemate-city"

	mint := func(aud string, exp time.Time) string {
		return mintFirebaseToken(t, key, "testkid", "routemate-city", aud, "firebase-uid-1", "user@example.com", true, fixed, exp)
	}

	t.Run("valid token verifies", func(t *testing.T) {
		uid, email, verified, err := srv.VerifyIDToken(t.Context(), mint("routemate-city", fixed.Add(time.Hour)))
		if err != nil {
			t.Fatalf("verify: %v", err)
		}
		if uid == "" || email == "" {
			t.Fatalf("empty identity: %q %q", uid, email)
		}
		if !verified {
			t.Fatal("verified claim lost")
		}
	})

	t.Run("expired token refused", func(t *testing.T) {
		if _, _, _, err := srv.VerifyIDToken(t.Context(), mint("routemate-city", fixed.Add(-time.Minute))); err == nil {
			t.Fatal("expired token accepted")
		}
	})

	t.Run("wrong audience refused", func(t *testing.T) {
		if _, _, _, err := srv.VerifyIDToken(t.Context(), mint("other-project", fixed.Add(time.Hour))); err == nil {
			t.Fatal("wrong audience accepted")
		}
	})

	t.Run("wrong issuer refused", func(t *testing.T) {
		forged := mintFirebaseToken(t, key, "testkid", "evil-project", "routemate-city", "firebase-uid-1", "user@example.com", true, fixed, fixed.Add(time.Hour))
		if _, _, _, err := srv.VerifyIDToken(t.Context(), forged); err == nil {
			t.Fatal("wrong issuer accepted")
		}
	})

	t.Run("token signed by another key refused", func(t *testing.T) {
		forged := mintFirebaseToken(t, other, "testkid", "routemate-city", "routemate-city", "firebase-uid-1", "user@example.com", true, fixed, fixed.Add(time.Hour))
		if _, _, _, err := srv.VerifyIDToken(t.Context(), forged); err == nil {
			t.Fatal("forged signature accepted")
		}
	})

	t.Run("tampered payload refused", func(t *testing.T) {
		parts := strings.Split(mint("routemate-city", fixed.Add(time.Hour)), ".")
		if len(parts) != 3 {
			t.Fatalf("minted token has %d parts", len(parts))
		}
		raw, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		tampered := strings.Replace(string(raw), "user@example.com", "user@example.con", 1)
		if tampered == string(raw) {
			t.Fatal("tamper left the payload unchanged")
		}
		forged := parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(tampered)) + "." + parts[2]
		if _, _, _, err := srv.VerifyIDToken(t.Context(), forged); err == nil {
			t.Fatal("tampered payload accepted")
		}
	})

	t.Run("alg none refused", func(t *testing.T) {
		payload, _ := json.Marshal(map[string]any{"sub": "x"})
		enc := base64.RawURLEncoding
		forged := enc.EncodeToString([]byte(`{"alg":"none","kid":"testkid"}`)) + "." + enc.EncodeToString(payload) + "."
		if _, _, _, err := srv.VerifyIDToken(t.Context(), forged); err == nil {
			t.Fatal("alg none accepted")
		}
	})

	t.Run("alg HS256 refused", func(t *testing.T) {
		mac := hmac.New(sha256.New, []byte("secret"))
		mac.Write([]byte("unsigned"))
		enc := base64.RawURLEncoding
		forged := enc.EncodeToString([]byte(`{"alg":"HS256","kid":"testkid"}`)) + "." +
			enc.EncodeToString([]byte(`{"sub":"x"}`)) + "." + enc.EncodeToString(mac.Sum(nil))
		if _, _, _, err := srv.VerifyIDToken(t.Context(), forged); err == nil {
			t.Fatal("alg HS256 accepted")
		}
	})

	t.Run("first sign-in creates user row", func(t *testing.T) {
		u, err := srv.UpsertUserFromFirebase(t.Context(), "firebase-uid-1", "user@example.com", true)
		if err != nil {
			t.Fatalf("upsert: %v", err)
		}
		if u.FirebaseUID == "" || u.Email == "" {
			t.Fatalf("bad user row: %+v", u)
		}
		again, err := srv.UpsertUserFromFirebase(t.Context(), "firebase-uid-1", "user@example.com", true)
		if err != nil {
			t.Fatalf("second upsert: %v", err)
		}
		if again.ID != u.ID {
			t.Fatalf("second sign-in made a new row: %s vs %s", again.ID, u.ID)
		}
	})

	t.Run("verified email links existing row", func(t *testing.T) {
		srv2, _, _ := newTestServer(t)
		srv2.store.now = func() time.Time { return fixed }
		srv2.now = func() time.Time { return fixed }
		srv2.firebaseKeys = map[string]*rsa.PublicKey{"testkid": &key.PublicKey}
		srv2.firebaseProject = "routemate-city"
		emailUser, err := srv2.store.CreateUser(t.Context(), "linked@example.com")
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		linked, err := srv2.UpsertUserFromFirebase(t.Context(), "firebase-uid-9", "linked@example.com", true)
		if err != nil {
			t.Fatalf("verified link: %v", err)
		}
		if linked.ID != emailUser.ID || linked.FirebaseUID != "firebase-uid-9" {
			t.Fatalf("verified link made a new row or lost the uid: %+v", linked)
		}
	})

	t.Run("unverified email never links existing row", func(t *testing.T) {
		srv2, _, _ := newTestServer(t)
		srv2.store.now = func() time.Time { return fixed }
		srv2.now = func() time.Time { return fixed }
		emailUser, err := srv2.store.CreateUser(t.Context(), "victim@example.com")
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		if _, err := srv2.UpsertUserFromFirebase(t.Context(), "attacker-uid", "victim@example.com", false); err == nil {
			t.Fatal("unverified email took over the row")
		}
		kept, err := srv2.store.GetUser(t.Context(), emailUser.ID)
		if err != nil {
			t.Fatalf("get user: %v", err)
		}
		if kept.FirebaseUID != "" {
			t.Fatalf("unverified link attached a uid: %+v", kept)
		}
	})

	t.Run("row with another uid is never relinked", func(t *testing.T) {
		srv2, _, _ := newTestServer(t)
		srv2.store.now = func() time.Time { return fixed }
		srv2.now = func() time.Time { return fixed }
		first, err := srv2.UpsertUserFromFirebase(t.Context(), "firebase-uid-a", "held@example.com", true)
		if err != nil {
			t.Fatalf("first upsert: %v", err)
		}
		if _, err := srv2.UpsertUserFromFirebase(t.Context(), "firebase-uid-b", "held@example.com", true); err == nil {
			t.Fatal("second uid took over the row")
		}
		kept, err := srv2.store.GetUserByFirebaseUID(t.Context(), "firebase-uid-a")
		if err != nil {
			t.Fatalf("original uid lost its row: %v", err)
		}
		if kept.ID != first.ID {
			t.Fatalf("row changed under the original uid: %+v", kept)
		}
	})

	t.Run("an unproven or missing email creates no account", func(t *testing.T) {
		for _, tc := range []struct {
			email    string
			verified bool
		}{{"new@example.com", false}, {"", true}} {
			if _, err := srv.UpsertUserFromFirebase(t.Context(), "fresh-uid", tc.email, tc.verified); err == nil {
				t.Fatalf("account created for %+v", tc)
			}
			if _, err := srv.store.GetUserByFirebaseUID(t.Context(), "fresh-uid"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("row left behind for %+v: %v", tc, err)
			}
		}
	})

	t.Run("email case does not split accounts", func(t *testing.T) {
		existing, err := srv.store.CreateUser(t.Context(), "mixed@example.com")
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		got, err := srv.UpsertUserFromFirebase(t.Context(), "mixed-uid", "Mixed@Example.com", true)
		if err != nil || got.ID != existing.ID {
			t.Fatalf("got row %+v, err %v; want the existing %s", got, err, existing.ID)
		}
	})
}
