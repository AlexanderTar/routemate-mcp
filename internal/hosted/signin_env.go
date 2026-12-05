package hosted

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// Settings of Sign in with Google and Apple, documented in docs/sign-in.md.
const (
	firebaseAPIKeyEnv     = "ROUTEMATE_FIREBASE_API_KEY"
	googleClientIDEnv     = "ROUTEMATE_GOOGLE_CLIENT_ID"
	googleClientSecretEnv = "ROUTEMATE_GOOGLE_CLIENT_SECRET"
	appleServicesIDEnv    = "ROUTEMATE_APPLE_SERVICES_ID"
	appleTeamIDEnv        = "ROUTEMATE_APPLE_TEAM_ID"
	appleKeyIDEnv         = "ROUTEMATE_APPLE_KEY_ID"
	appleKeyPathEnv       = "ROUTEMATE_APPLE_KEY_PATH"
	// appleKeyEnv holds the .p8 body itself. It wins over the key path.
	appleKeyEnv = "ROUTEMATE_APPLE_KEY"
)

// SignInConfigFromEnv reads the Google and Apple sign-in settings. Call it
// at startup: it logs which provider is off and which setting is why.
func SignInConfigFromEnv(getenv func(string) string, logger *slog.Logger) SignInConfig {
	// on reports whether a provider has every setting it needs.
	on := func(provider string, names ...string) bool {
		var missing []string
		for _, name := range append([]string{firebaseAPIKeyEnv}, names...) {
			if getenv(name) == "" {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			logger.Warn(provider+" sign-in is off", "missing", strings.Join(missing, " "))
		}
		return len(missing) == 0
	}
	cfg := SignInConfig{FirebaseAPIKey: getenv(firebaseAPIKeyEnv)}
	if on("google", googleClientIDEnv, googleClientSecretEnv) {
		cfg.Google = GoogleConfig{ClientID: getenv(googleClientIDEnv), ClientSecret: getenv(googleClientSecretEnv)}
	}
	if on("apple", appleServicesIDEnv, appleTeamIDEnv, appleKeyIDEnv) {
		key, source, err := appleKey(getenv)
		if err != nil {
			logger.Warn("apple sign-in is off", "setting", source, "reason", err.Error())
			return cfg
		}
		cfg.Apple = AppleConfig{
			ServicesID: getenv(appleServicesIDEnv),
			TeamID:     getenv(appleTeamIDEnv),
			KeyID:      getenv(appleKeyIDEnv),
			Key:        key,
		}
	}
	return cfg
}

// appleKey returns the Apple signing key: the .p8 body from the
// environment first, the key file second. source names the setting to fix.
func appleKey(getenv func(string) string) (*ecdsa.PrivateKey, string, error) {
	if inline := getenv(appleKeyEnv); inline != "" {
		key, err := parseAppleKey([]byte(inline))
		if err != nil {
			return nil, appleKeyEnv, err
		}
		return key, appleKeyEnv, nil
	}
	path := getenv(appleKeyPathEnv)
	if path == "" {
		return nil, appleKeyPathEnv, errors.New("hosted: apple key: set the key or its path")
	}
	key, err := readAppleKey(path)
	if err != nil {
		return nil, appleKeyPathEnv, err
	}
	return key, appleKeyPathEnv, nil
}

// readAppleKey reads the .p8 file Apple hands out. Its errors never quote
// the file's content.
func readAppleKey(path string) (*ecdsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("hosted: apple key: %w", err)
	}
	return parseAppleKey(raw)
}

// parseAppleKey parses a .p8 body. Its errors never quote the key.
func parseAppleKey(raw []byte) (*ecdsa.PrivateKey, error) {
	wrongKind := errors.New("hosted: apple key: not a P-256 private key in PKCS#8 PEM form")
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, wrongKind
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, wrongKind
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, wrongKind
	}
	return key, nil
}
