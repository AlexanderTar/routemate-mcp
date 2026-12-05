package hosted

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"
)

// decide runs a signed-in user's consent decision and returns where the
// browser is sent back to.
func decide(t *testing.T, srv *Server, clientID, redirectURI, decision string) *url.URL {
	t.Helper()
	rec, status := authorizeStatus(srv, clientID, redirectURI)
	if status != http.StatusOK {
		t.Fatalf("consent = %d, want 200", status)
	}
	answered := postWithCookie(srv, "/authorize", url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {testChallenge},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz"},
		"decision":              {decision},
		"csrf_token":            {csrfFromBody(t, rec.Body.String())},
	}, rec.Result().Cookies()...)
	loc, err := url.Parse(answered.Header().Get("Location"))
	if err != nil || answered.Code != http.StatusFound {
		t.Fatalf("%s = %d %q", decision, answered.Code, answered.Header().Get("Location"))
	}
	return loc
}

// TestAuthorizationResponseIssuer names this server on both outcomes, so a
// client talking to several servers can tell whose answer it got (RFC 9207).
func TestAuthorizationResponseIssuer(t *testing.T) {
	srv, _, client := newTestServer(t)
	for _, tc := range []struct{ decision, param string }{
		{"allow", "code"},
		{"deny", "error"},
	} {
		q := decide(t, srv, client.ID, "https://app.example.com/callback", tc.decision).Query()
		if q.Get(tc.param) == "" || q.Get("state") != "xyz" || q.Get("iss") != "https://auth.example.com" {
			t.Errorf("%s redirect query = %v", tc.decision, q)
		}
	}
}

func register(srv *Server, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "https://auth.example.com/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

type registration struct {
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	IssuedAt     int64    `json:"client_id_issued_at"`
	RedirectURIs []string `json:"redirect_uris"`
	AuthMethod   string   `json:"token_endpoint_auth_method"`
	Secret       string   `json:"client_secret"`
	Error        string   `json:"error"`
}

// TestDynamicRegistration covers a client with no metadata document: it
// registers, then completes consent and the code exchange.
func TestDynamicRegistration(t *testing.T) {
	srv, user, _ := newTestServer(t)
	rec := register(srv, `{"client_name":"Desk Agent","redirect_uris":["http://127.0.0.1/cb"],`+
		`"grant_types":["authorization_code","refresh_token"],"scope":"journeys"}`)
	var got registration
	if err := jsonv2.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.Code, rec.Body)
	}
	if got.ClientID == "" || got.IssuedAt != srv.clock().Unix() || got.AuthMethod != "none" || got.Secret != "" ||
		got.ClientName != "Desk Agent" || len(got.RedirectURIs) != 1 || got.RedirectURIs[0] != "http://127.0.0.1/cb" {
		t.Fatalf("registration = %+v", got)
	}
	redirect := "http://127.0.0.1:49152/cb"
	code, body := postForm(t, srv, "/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {decide(t, srv, got.ClientID, redirect, "allow").Query().Get("code")},
		"code_verifier": {testVerifier},
		"client_id":     {got.ClientID},
		"redirect_uri":  {redirect},
	})
	if code != http.StatusOK || body.AccessToken == "" {
		t.Fatalf("token = %d", code)
	}
	apps, err := srv.ListGrants(t.Context(), user.ID)
	if err != nil || len(apps) != 1 || apps[0].Name != "Desk Agent" {
		t.Fatalf("apps = %+v, %v", apps, err)
	}
}

func TestRegistrationRefusals(t *testing.T) {
	srv, _, _ := newTestServer(t)
	ok := `"redirect_uris":["https://app.example.com/cb"]`
	for _, tc := range []struct{ name, body, want string }{
		{"no redirect_uris", `{"client_name":"x"}`, "invalid_redirect_uri"},
		{"plain http redirect", `{"redirect_uris":["http://app.example.com/cb"]}`, "invalid_redirect_uri"},
		{"script redirect", `{"redirect_uris":["javascript:alert(1)"]}`, "invalid_redirect_uri"},
		{"fragment", `{"redirect_uris":["https://app.example.com/cb#x"]}`, "invalid_redirect_uri"},
		{"userinfo", `{"redirect_uris":["https://a@app.example.com/cb"]}`, "invalid_redirect_uri"},
		{"lookalike host", "{\"redirect_uris\":[\"https://\u0430pp.example.com/cb\"]}", "invalid_redirect_uri"},
		{"shared secret", `{` + ok + `,"token_endpoint_auth_method":"client_secret_basic"}`, "invalid_client_metadata"},
		{"not JSON", `redirect_uris=x`, "invalid_client_metadata"},
		{"oversize", `{` + ok + `,"padding":"` + strings.Repeat("a", 9<<10) + `"}`, "invalid_client_metadata"},
	} {
		rec := register(srv, tc.body)
		var got registration
		if err := jsonv2.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusBadRequest || got.Error != tc.want {
			t.Errorf("%s: %d %s, want 400 %s", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
}

// TestRegistrationLimit bounds what an anonymous caller can write: the
// endpoint stops for a while after a burst, then opens again.
func TestRegistrationLimit(t *testing.T) {
	srv, _, _ := newTestServer(t)
	now := srv.clock()
	srv.store.now = func() time.Time { return now }
	body := func(i int) string {
		return fmt.Sprintf(`{"redirect_uris":["https://app.example.com/cb/%d"]}`, i)
	}
	accepted := 0
	for i := range 500 {
		rec := register(srv, body(i))
		if rec.Code == http.StatusTooManyRequests {
			break
		}
		if rec.Code != http.StatusCreated {
			t.Fatalf("register %d = %d", i, rec.Code)
		}
		accepted++
	}
	if accepted < 20 || accepted >= 500 {
		t.Fatalf("accepted %d registrations in one instant, want a bounded burst", accepted)
	}
	now = now.Add(2 * time.Hour)
	if rec := register(srv, body(0)); rec.Code != http.StatusCreated {
		t.Fatalf("after the window = %d, want 201", rec.Code)
	}
}
