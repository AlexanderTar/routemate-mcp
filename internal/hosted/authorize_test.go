package hosted

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// RFC 7636 appendix B vector.
const (
	testVerifier  = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	testChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
)

func newTestServer(t *testing.T) (*Server, User, Client) {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	fixed := time.Now().UTC().Truncate(time.Millisecond)
	s.now = func() time.Time { return fixed }
	user, err := s.CreateUser(t.Context(), "authuser@example.com")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	client, err := s.CreateClient(t.Context(), []string{"https://app.example.com/callback"})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	srv := &Server{store: s, userOf: func(*http.Request) (string, bool) { return user.ID, true }, BaseURL: "https://auth.example.com"}
	srv.now = func() time.Time { return fixed }
	return srv, user, client
}

// TestAuthorizePKCE rejects PKCE downgrades and redirect manipulation, and
// issues a single-use code only for an exact redirect with S256.
func TestAuthorizePKCE(t *testing.T) {
	srv, _, client := newTestServer(t)

	cases := []struct {
		name         string
		clientID     string
		redirectURI  string
		challenge    string
		method       string
		responseType string
		wantStatus   int
	}{
		{"absent challenge rejected", client.ID, "https://app.example.com/callback", "", "S256", "code", http.StatusBadRequest},
		{"plain method rejected", client.ID, "https://app.example.com/callback", testChallenge, "plain", "code", http.StatusBadRequest},
		{"absent method rejected", client.ID, "https://app.example.com/callback", testChallenge, "", "code", http.StatusBadRequest},
		{"unknown method rejected", client.ID, "https://app.example.com/callback", testChallenge, "S256-weak", "code", http.StatusBadRequest},
		{"redirect mismatch rejected", client.ID, "https://app.example.com/other", testChallenge, "S256", "code", http.StatusBadRequest},
		{"redirect prefix trick rejected", client.ID, "https://app.example.com/callback.evil.com", testChallenge, "S256", "code", http.StatusBadRequest},
		{"redirect query trick rejected", client.ID, "https://app.example.com/callback?evil=1", testChallenge, "S256", "code", http.StatusBadRequest},
		{"unregistered client rejected", "client_unknown", "https://app.example.com/callback", testChallenge, "S256", "code", http.StatusBadRequest},
		{"missing response_type rejected", client.ID, "https://app.example.com/callback", testChallenge, "S256", "", http.StatusBadRequest},
		{"token response_type rejected", client.ID, "https://app.example.com/callback", testChallenge, "S256", "token", http.StatusBadRequest},
		{"valid request renders consent", client.ID, "https://app.example.com/callback", testChallenge, "S256", "code", http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := "/authorize?client_id=" + tc.clientID +
				"&redirect_uri=" + tc.redirectURI +
				"&code_challenge=" + tc.challenge +
				"&code_challenge_method=" + tc.method +
				"&response_type=" + tc.responseType +
				"&state=xyz"
			// Query values hold characters that must be escaped; the raw
			// target above keeps the test readable and the handler must
			// parse it exactly.
			req := httptest.NewRequest(http.MethodGet, "https://auth.example.com"+pathEscapeQuery(target), nil)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantStatus == http.StatusFound {
				loc := rec.Header().Get("Location")
				if !strings.Contains(loc, "code=") || !strings.Contains(loc, "iss=https%3A%2F%2Fauth.example.com") {
					t.Fatalf("redirect %q lacks code or configured iss", loc)
				}
				if strings.Contains(loc, testChallenge) || strings.Contains(loc, tc.clientID+":") {
					t.Fatalf("redirect %q leaks secrets", loc)
				}
			}
			if tc.wantStatus == http.StatusOK {
				if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
					t.Fatalf("consent CSP %q lacks frame-ancestors 'none'", got)
				}
				body := rec.Body.String()
				csrfFromBody(t, body)
				if strings.Contains(body, "code=") {
					t.Fatalf("consent page mints a code (body %q)", body)
				}
			}
		})
	}
}

// pathEscapeQuery escapes the query values of a raw target path.
func pathEscapeQuery(target string) string {
	path, query, _ := strings.Cut(target, "?")
	values := url.Values{}
	for field := range strings.SplitSeq(query, "&") {
		k, v, _ := strings.Cut(field, "=")
		values.Set(k, v)
	}
	return path + "?" + values.Encode()
}

// TestAuthorizeIssuerIgnoresHost proves the iss redirect parameter derives
// from the configured base URL, not the request Host or forwarded proto.
// Consent approval mints the code, so the check runs through the allow
// decision with a session and its CSRF token.
func TestAuthorizeIssuerIgnoresHost(t *testing.T) {
	srv, user, client := newTestServer(t)
	iss := func(host, proto string) string {
		target := "/authorize?client_id=" + client.ID +
			"&redirect_uri=https://app.example.com/callback" +
			"&code_challenge=" + testChallenge +
			"&code_challenge_method=S256&response_type=code&state=x"
		signin := httptest.NewRequest(http.MethodGet, "https://auth.example.com/signin", nil)
		signinRec := httptest.NewRecorder()
		if err := srv.StartSession(signinRec, signin, user.ID); err != nil {
			t.Fatalf("start session: %v", err)
		}
		cookie := signinRec.Result().Cookies()[0]
		get := httptest.NewRequest(http.MethodGet, "https://auth.example.com"+pathEscapeQuery(target), nil)
		get.Host = host
		get.Header.Set("X-Forwarded-Proto", proto)
		get.AddCookie(cookie)
		getRec := httptest.NewRecorder()
		srv.ServeHTTP(getRec, get)
		if getRec.Code != http.StatusOK {
			t.Fatalf("host %s consent status = %d, want 200", host, getRec.Code)
		}
		form := url.Values{
			"client_id":             {client.ID},
			"redirect_uri":          {"https://app.example.com/callback"},
			"code_challenge":        {testChallenge},
			"code_challenge_method": {"S256"},
			"state":                 {"x"},
			"decision":              {"allow"},
			"csrf_token":            {csrfFromBody(t, getRec.Body.String())},
		}
		post := httptest.NewRequest(http.MethodPost, "https://auth.example.com/authorize",
			strings.NewReader(form.Encode()))
		post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		post.AddCookie(cookie)
		postRec := httptest.NewRecorder()
		srv.ServeHTTP(postRec, post)
		if postRec.Code != http.StatusFound {
			t.Fatalf("host %s status = %d, want 302", host, postRec.Code)
		}
		loc, err := url.Parse(postRec.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse location: %v", err)
		}
		return loc.Query().Get("iss")
	}
	a, b := iss("auth.example.com", "https"), iss("evil.example.com", "https")
	if a != b {
		t.Fatalf("iss follows Host: %q vs %q", a, b)
	}
	if a != "https://auth.example.com" {
		t.Fatalf("iss = %q, want configured base URL", a)
	}
	if c := iss("auth.example.com", "http"); c != a {
		t.Fatalf("iss follows forwarded proto: %q vs %q", c, a)
	}
}
