package hosted

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeKey writes key as a PKCS#8 PEM file, the form of Apple's .p8.
func writeKey(t *testing.T, key crypto.PrivateKey) (path, body string) {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	path = filepath.Join(t.TempDir(), "AuthKey_TEST.p8")
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return path, strings.Split(string(pemBytes), "\n")[1]
}

// TestSignInConfigFromEnv proves a missing or bad setting switches off only
// the provider that needs it, and startup says which setting.
func TestSignInConfigFromEnv(t *testing.T) {
	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	good, keyBody := writeKey(t, p256)
	wrongCurve, _ := writeKey(t, p384)
	inline, err := os.ReadFile(good)
	if err != nil {
		t.Fatalf("read key: %v", err)
	}
	full := map[string]string{
		"ROUTEMATE_FIREBASE_API_KEY":     testFirebaseAPIKey,
		"ROUTEMATE_GOOGLE_CLIENT_ID":     testGoogleClientID,
		"ROUTEMATE_GOOGLE_CLIENT_SECRET": testGoogleClientSecret,
		"ROUTEMATE_APPLE_SERVICES_ID":    testAppleServicesID,
		"ROUTEMATE_APPLE_TEAM_ID":        testAppleTeamID,
		"ROUTEMATE_APPLE_KEY_ID":         testAppleKeyID,
		"ROUTEMATE_APPLE_KEY_PATH":       good,
	}
	for _, tc := range []struct {
		name          string
		change        map[string]string
		google, apple bool
		say           []string
	}{
		{"everything set", nil, true, true, nil},
		{"no google secret", map[string]string{"ROUTEMATE_GOOGLE_CLIENT_SECRET": ""}, false, true,
			[]string{"google sign-in is off", "ROUTEMATE_GOOGLE_CLIENT_SECRET"}},
		{"no apple team", map[string]string{"ROUTEMATE_APPLE_TEAM_ID": ""}, true, false,
			[]string{"apple sign-in is off", "ROUTEMATE_APPLE_TEAM_ID"}},
		{"no key file", map[string]string{"ROUTEMATE_APPLE_KEY_PATH": good + ".missing"}, true, false,
			[]string{"apple sign-in is off", "ROUTEMATE_APPLE_KEY_PATH"}},
		{"key of the wrong kind", map[string]string{"ROUTEMATE_APPLE_KEY_PATH": wrongCurve}, true, false,
			[]string{"apple sign-in is off", "P-256"}},
		{"key from the environment", map[string]string{"ROUTEMATE_APPLE_KEY": string(inline), "ROUTEMATE_APPLE_KEY_PATH": ""}, true, true, nil},
		{"no firebase key", map[string]string{"ROUTEMATE_FIREBASE_API_KEY": ""}, false, false,
			[]string{"google sign-in is off", "apple sign-in is off", "ROUTEMATE_FIREBASE_API_KEY"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := maps.Clone(full)
			maps.Copy(env, tc.change)
			var log bytes.Buffer
			cfg := SignInConfigFromEnv(func(name string) string { return env[name] },
				slog.New(slog.NewTextHandler(&log, nil)))
			h := newSignInHarness(t)
			srv := New(h.srv.store, Options{BaseURL: testOrigin, SignIn: cfg})
			for provider, on := range map[string]bool{"google": tc.google, "apple": tc.apple} {
				want := http.StatusNotFound
				if on {
					want = http.StatusFound
				}
				if got := newBrowser(srv).get("/signin/" + provider).Code; got != want {
					t.Errorf("GET /signin/%s = %d, want %d", provider, got, want)
				}
			}
			if rec := newBrowser(srv).get("/signin"); rec.Code != http.StatusOK {
				t.Errorf("sign-in page = %d", rec.Code)
			}
			for _, want := range tc.say {
				if !strings.Contains(log.String(), want) {
					t.Errorf("startup log lacks %q: %s", want, log.String())
				}
			}
			if tc.say == nil && log.Len() != 0 {
				t.Errorf("startup log = %s, want nothing", log.String())
			}
			if strings.Contains(log.String(), keyBody) || strings.Contains(log.String(), testGoogleClientSecret) {
				t.Errorf("startup log holds a secret: %s", log.String())
			}
		})
	}
}

// TestProviderSignInLogs proves both flows, working and failing, leave logs
// that say what went wrong without codes, tokens, secrets or keys, even when
// a provider's error quotes them back.
func TestProviderSignInLogs(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	previous := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(previous) })

	h, f := newProviderHarness(t)
	handler := LogRequests(logger, h.srv)
	// callback runs one sign-in and serves its callback through the request
	// log. change rewires the fake, or the callback, once the code is known.
	callback := func(provider string, change func(code string, params url.Values)) {
		b := newBrowser(h.srv)
		state, code := f.consent(t, provider, startSignIn(t, b, provider, ""))
		f.tokenError, f.idpError = "", ""
		form := url.Values{"state": {state}, "code": {code}}
		if change != nil {
			change(code, form)
		}
		req := httptest.NewRequest(http.MethodGet, testOrigin+"/signin/"+provider+"/callback?"+form.Encode(), nil)
		if provider == "apple" {
			req = httptest.NewRequest(http.MethodPost, testOrigin+appleCallback, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for _, c := range b.cookies {
			req.AddCookie(c)
		}
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}
	for _, provider := range []string{"google", "apple"} {
		callback(provider, nil)
		callback(provider, func(code string, _ url.Values) {
			f.tokenError = `{"error":"invalid_grant","error_description":"bad ` + code + ` ` + testGoogleClientSecret + `"}`
		})
		callback(provider, func(code string, _ url.Values) {
			f.idpError = `{"error":{"message":"INVALID_IDP_RESPONSE : ` + code + ` ` + testGoogleClientSecret + `"}}`
		})
		callback(provider, func(code string, _ url.Values) { f.tokenError = `{"error":"` + code + `"}` })
		callback(provider, func(_ string, params url.Values) { params.Set("error", "access_denied") })
	}

	got := log.String()
	for _, want := range []string{`"provider":"google"`, `"provider":"apple"`, "invalid_grant", "INVALID_IDP_RESPONSE"} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
	if len(f.issued) < 10 {
		t.Fatalf("only %d values to look for", len(f.issued))
	}
	for _, secret := range append(f.issued, testGoogleClientSecret, testFirebaseAPIKey) {
		if strings.Contains(got, secret) || strings.Contains(got, url.QueryEscape(secret)) {
			t.Errorf("log holds %q", secret)
		}
	}
}
