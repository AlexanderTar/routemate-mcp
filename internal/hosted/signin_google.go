package hosted

import "time"

// googleProvider is Sign in with Google: authorization code with PKCE.
func googleProvider(cfg GoogleConfig) idProvider {
	return idProvider{
		name:         "google",
		label:        "Google",
		firebaseID:   "google.com",
		authorizeURL: "https://accounts.google.com/o/oauth2/v2/auth",
		tokenURL:     "https://oauth2.googleapis.com/token",
		clientID:     cfg.ClientID,
		clientSecret: func(time.Time) (string, error) { return cfg.ClientSecret, nil },
		scope:        "openid email",
		pkce:         true,
	}
}
