package hosted

import (
	"strings"
	"testing"
)

// Hosted mode fails fast: a missing secret names its variable and never
// prints a value, so the operator fixes the environment instead of reading
// a broken sign-in or billing page.
func TestHostedConfigFromEnv(t *testing.T) {
	full := map[string]string{
		"PORT":                            "8080",
		"ROUTEMATE_DB":                    "/data/routemate.db",
		"ROUTEMATE_BASE_URL":              "https://routemate.city",
		"TFL_APP_KEY":                     "backend-key",
		"ROUTEMATE_FIREBASE_PROJECT":      "routemate-city",
		"ROUTEMATE_FIREBASE_API_KEY":      "firebase-key",
		"ROUTEMATE_RESEND_API_KEY":        "resend-key",
		"ROUTEMATE_RESEND_FROM":           "sign-in@routemate.city",
		"ROUTEMATE_STRIPE_SECRET_KEY":     "sk-live-key",
		"ROUTEMATE_STRIPE_WEBHOOK_SECRET": "whsec-live-secret",
		"ROUTEMATE_STRIPE_PRICE_MONTHLY":  "price-monthly",
		"ROUTEMATE_STRIPE_PRICE_YEARLY":   "price-yearly",
		"ROUTEMATE_TOKEN_KEY":             "0123456789abcdef0123456789abcdef",
	}
	getenv := func(env map[string]string) func(string) string {
		return func(key string) string { return env[key] }
	}

	t.Run("complete environment loads", func(t *testing.T) {
		cfg, err := HostedConfigFromEnv(getenv(full))
		if err != nil {
			t.Fatalf("config: %v", err)
		}
		if cfg.Port != "8080" || cfg.DBPath != "/data/routemate.db" || cfg.BackendKey != "backend-key" {
			t.Errorf("config = %+v, want the environment's values", cfg)
		}
		if cfg.PriceMonthly != "price-monthly" || cfg.PriceYearly != "price-yearly" {
			t.Errorf("config prices = %q/%q, want the environment's", cfg.PriceMonthly, cfg.PriceYearly)
		}
	})

	required := []string{
		"TFL_APP_KEY",
		"ROUTEMATE_FIREBASE_PROJECT",
		"ROUTEMATE_FIREBASE_API_KEY",
		"ROUTEMATE_RESEND_API_KEY",
		"ROUTEMATE_RESEND_FROM",
		"ROUTEMATE_STRIPE_SECRET_KEY",
		"ROUTEMATE_STRIPE_WEBHOOK_SECRET",
		"ROUTEMATE_TOKEN_KEY",
	}
	for _, missing := range required {
		t.Run("missing "+missing, func(t *testing.T) {
			env := map[string]string{}
			for k, v := range full {
				env[k] = "sentinel-" + v
			}
			delete(env, missing)
			_, err := HostedConfigFromEnv(getenv(env))
			if err == nil {
				t.Fatalf("config without %s = nil, want an error", missing)
			}
			if !strings.Contains(err.Error(), missing) {
				t.Errorf("error %q does not name %s", err, missing)
			}
			if strings.Contains(err.Error(), "sentinel-") {
				t.Errorf("error %q prints a secret value", err)
			}
		})
	}

	t.Run("short token key fails without printing it", func(t *testing.T) {
		env := map[string]string{}
		for k, v := range full {
			env[k] = v
		}
		env["ROUTEMATE_TOKEN_KEY"] = "too-short"
		_, err := HostedConfigFromEnv(getenv(env))
		if err == nil {
			t.Fatal("config with a short token key = nil, want an error")
		}
		if !strings.Contains(err.Error(), "ROUTEMATE_TOKEN_KEY") {
			t.Errorf("error %q does not name ROUTEMATE_TOKEN_KEY", err)
		}
		if strings.Contains(err.Error(), "too-short") {
			t.Errorf("error %q prints the key", err)
		}
	})

	t.Run("port and paths default", func(t *testing.T) {
		env := map[string]string{}
		for k, v := range full {
			env[k] = v
		}
		delete(env, "PORT")
		delete(env, "ROUTEMATE_DB")
		cfg, err := HostedConfigFromEnv(getenv(env))
		if err != nil {
			t.Fatalf("config: %v", err)
		}
		if cfg.Port == "" || cfg.DBPath == "" {
			t.Errorf("config = %+v, want defaults for port and db", cfg)
		}
	})

	t.Run("mail domain follows the sender", func(t *testing.T) {
		for from, want := range map[string]string{
			"RouteMate <signin@routemate.city>": "routemate.city",
			"signin@routemate.city":             "routemate.city",
			"Waymark <signin@waymark.example>":  "waymark.example",
		} {
			env := map[string]string{}
			for k, v := range full {
				env[k] = v
			}
			env["ROUTEMATE_RESEND_FROM"] = from
			cfg, err := HostedConfigFromEnv(getenv(env))
			if err != nil {
				t.Fatalf("config: %v", err)
			}
			if cfg.MailDomain != want {
				t.Errorf("sender %q: mail domain = %q, want %q", from, cfg.MailDomain, want)
			}
		}
	})

	t.Run("mail domain falls back without a sender domain", func(t *testing.T) {
		env := map[string]string{}
		for k, v := range full {
			env[k] = v
		}
		env["ROUTEMATE_RESEND_FROM"] = "not-an-address"
		cfg, err := HostedConfigFromEnv(getenv(env))
		if err != nil {
			t.Fatalf("config: %v", err)
		}
		if cfg.MailDomain != "routemate.city" {
			t.Errorf("mail domain = %q, want routemate.city", cfg.MailDomain)
		}
	})

	t.Run("missing base URL fails fast", func(t *testing.T) {
		env := map[string]string{}
		for k, v := range full {
			env[k] = v
		}
		delete(env, "ROUTEMATE_BASE_URL")
		_, err := HostedConfigFromEnv(getenv(env))
		if err == nil {
			t.Fatal("config without ROUTEMATE_BASE_URL = nil, want an error naming it")
		}
		if !strings.Contains(err.Error(), "ROUTEMATE_BASE_URL") {
			t.Errorf("error %q does not name ROUTEMATE_BASE_URL", err)
		}
	})
}
