package hosted

import (
	"cmp"
	"fmt"
	"net/mail"
	"strings"
)

// Environment names for everything serve --hosted needs. Secrets never
// appear in errors, only these names do.
const (
	portEnv            = "PORT"
	databasePathEnv    = "ROUTEMATE_DB"
	baseURLEnv         = "ROUTEMATE_BASE_URL"
	backendKeyEnv      = "TFL_APP_KEY"
	firebaseProjectEnv = "ROUTEMATE_FIREBASE_PROJECT"
	resendKeyEnv       = "ROUTEMATE_RESEND_API_KEY"
	resendFromEnv      = "ROUTEMATE_RESEND_FROM"
	stripeSecretEnv    = "ROUTEMATE_STRIPE_SECRET_KEY"
	stripeWebhookEnv   = "ROUTEMATE_STRIPE_WEBHOOK_SECRET"
	priceMonthlyEnv    = "ROUTEMATE_STRIPE_PRICE_MONTHLY"
	priceYearlyEnv     = "ROUTEMATE_STRIPE_PRICE_YEARLY"
	tokenKeyEnv        = "ROUTEMATE_TOKEN_KEY"
)

// minHostedTokenKeyBytes is the shortest signing key serve --hosted
// accepts, matching the route token's own minimum.
const minHostedTokenKeyBytes = 32

// mailDomainFrom is the domain contact addresses use: the domain of the
// configured sender, so replies go where mail is sent from. A sender
// without a usable domain falls back to the site's mail domain.
func mailDomainFrom(from string) string {
	addr, err := mail.ParseAddress(strings.TrimSpace(from))
	if err != nil {
		return defaultMailDomain
	}
	_, domain, ok := strings.Cut(addr.Address, "@")
	if !ok || !strings.Contains(domain, ".") {
		return defaultMailDomain
	}
	return domain
}

// HostedConfig is everything serve --hosted reads from the environment.
// PriceMonthly and PriceYearly are explicit Stripe price ids: when set,
// checkout uses them instead of looking the price up by its key.
type HostedConfig struct {
	Port    string
	DBPath  string
	BaseURL string
	// MailDomain is the domain contact addresses use, derived from the
	// sender the operator configured.
	MailDomain      string
	BackendKey      string
	FirebaseProject string
	FirebaseAPIKey  string
	ResendKey       string
	ResendFrom      string
	StripeSecret    string
	StripeWebhook   string
	PriceMonthly    string
	PriceYearly     string
	TokenKey        []byte
}

// HostedConfigFromEnv reads the hosted configuration. A missing value —
// including the base URL — fails fast with an error naming the variable,
// never its value.
func HostedConfigFromEnv(getenv func(string) string) (HostedConfig, error) {
	cfg := HostedConfig{
		Port:         cmp.Or(getenv(portEnv), "8080"),
		DBPath:       cmp.Or(getenv(databasePathEnv), "routemate.db"),
		BaseURL:      getenv(baseURLEnv),
		MailDomain:   mailDomainFrom(getenv(resendFromEnv)),
		BackendKey:   getenv(backendKeyEnv),
		ResendKey:    getenv(resendKeyEnv),
		ResendFrom:   getenv(resendFromEnv),
		StripeSecret: getenv(stripeSecretEnv),
		PriceMonthly: getenv(priceMonthlyEnv),
		PriceYearly:  getenv(priceYearlyEnv),
	}
	cfg.FirebaseProject = getenv(firebaseProjectEnv)
	cfg.FirebaseAPIKey = getenv(firebaseAPIKeyEnv)
	cfg.StripeWebhook = getenv(stripeWebhookEnv)
	for _, need := range []struct{ name, value string }{
		{baseURLEnv, cfg.BaseURL},
		{backendKeyEnv, cfg.BackendKey},
		{firebaseProjectEnv, cfg.FirebaseProject},
		{firebaseAPIKeyEnv, cfg.FirebaseAPIKey},
		{resendKeyEnv, cfg.ResendKey},
		{resendFromEnv, cfg.ResendFrom},
		{stripeSecretEnv, cfg.StripeSecret},
		{stripeWebhookEnv, cfg.StripeWebhook},
	} {
		if need.value == "" {
			return HostedConfig{}, fmt.Errorf("hosted: serve --hosted needs %s: set it in the environment", need.name)
		}
	}
	key := getenv(tokenKeyEnv)
	if len(key) < minHostedTokenKeyBytes {
		return HostedConfig{}, fmt.Errorf("hosted: %s holds %d bytes, want at least %d", tokenKeyEnv, len(key), minHostedTokenKeyBytes)
	}
	cfg.TokenKey = []byte(key)
	return cfg, nil
}
