package hosted

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"fmt"
	"time"
)

const (
	appleOrigin = "https://appleid.apple.com"
	// appleSecretLifetime is short: each secret is used once, at once.
	appleSecretLifetime = 5 * time.Minute
)

// appleProvider is Sign in with Apple. Asking for the name and email makes
// Apple answer with a cross-site form post, and its client secret is a JWT
// signed with the Services ID's key.
func appleProvider(cfg AppleConfig) idProvider {
	return idProvider{
		name:         "apple",
		label:        "Apple",
		firebaseID:   "apple.com",
		authorizeURL: appleOrigin + "/auth/authorize",
		tokenURL:     appleOrigin + "/auth/token",
		clientID:     cfg.ServicesID,
		clientSecret: cfg.clientSecret,
		scope:        "name email",
		formPost:     true,
	}
}

// clientSecret signs the ES256 JWT Apple takes as the client secret.
func (c AppleConfig) clientSecret(now time.Time) (string, error) {
	header, err := jsonv2.Marshal(map[string]string{"alg": "ES256", "kid": c.KeyID})
	if err != nil {
		return "", fmt.Errorf("hosted: apple client secret: %w", err)
	}
	claims, err := jsonv2.Marshal(map[string]any{
		"iss": c.TeamID,
		"sub": c.ServicesID,
		"aud": appleOrigin,
		"iat": now.Unix(),
		"exp": now.Add(appleSecretLifetime).Unix(),
	})
	if err != nil {
		return "", fmt.Errorf("hosted: apple client secret: %w", err)
	}
	enc := base64.RawURLEncoding
	unsigned := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, c.Key, sum[:])
	if err != nil {
		return "", fmt.Errorf("hosted: apple client secret: %w", err)
	}
	// JWS wants the two 32-byte halves side by side, not ASN.1.
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + enc.EncodeToString(sig), nil
}
