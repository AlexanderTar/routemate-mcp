package hosted

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"
)

// The test server's client sends example.com subdomains to the server, so a
// real client ID URL reaches it without DNS or the network.
const (
	docClientID = "https://client.example.com/oauth/client.json"
	docRedirect = "https://client.example.com/callback"
)

// goodDoc is a document of the shape Claude publishes.
const goodDoc = `{"client_id":"` + docClientID + `","client_name":"Example Assistant",` +
	`"redirect_uris":["` + docRedirect + `"],"token_endpoint_auth_method":"none",` +
	`"grant_types":["authorization_code","refresh_token","urn:ietf:params:oauth:grant-type:jwt-bearer"],` +
	`"response_types":["code"]}`

func serveDoc(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

// docServer returns a test server whose client metadata comes from handler.
func docServer(t *testing.T, handler http.Handler) (*Server, User) {
	t.Helper()
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	srv, user, _ := newTestServer(t)
	srv.cimd.transport = ts.Client().Transport
	return srv, user
}

// authorizeStatus asks for the consent page as a signed-in user.
func authorizeStatus(srv *Server, clientID, redirectURI string) (*httptest.ResponseRecorder, int) {
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {testChallenge},
		"code_challenge_method": {"S256"},
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://auth.example.com/authorize?"+q.Encode(), nil))
	return rec, rec.Code
}

// TestClientMetadataDocument connects a client known only by its metadata
// URL, and refuses every document that is wrong in one way.
func TestClientMetadataDocument(t *testing.T) {
	with := func(old, new string) http.HandlerFunc {
		if !strings.Contains(goodDoc, old) {
			panic("not in goodDoc: " + old)
		}
		return serveDoc(strings.Replace(goodDoc, old, new, 1))
	}
	method := `"token_endpoint_auth_method":"none"`
	cases := []struct {
		name     string
		handler  http.HandlerFunc
		redirect string
		want     int
	}{
		{"valid document", serveDoc(goodDoc), docRedirect, http.StatusOK},
		// The shape ChatGPT publishes: prefers a key, also supports none.
		{"private_key_jwt also offering none", with(method,
			`"token_endpoint_auth_method":"private_key_jwt","token_endpoint_auth_methods_supported":["none","private_key_jwt"]`), docRedirect, http.StatusOK},
		{"private_key_jwt only", with(method, `"token_endpoint_auth_method":"private_key_jwt"`), docRedirect, http.StatusBadRequest},
		{"shared secret method", with(method, `"token_endpoint_auth_method":"client_secret_basic"`), docRedirect, http.StatusBadRequest},
		{"carries a secret", with(method, method+`,"client_secret":"s3cret"`), docRedirect, http.StatusBadRequest},
		{"client_id of another URL", with(`"client_id":"`+docClientID, `"client_id":"https://other.example.com/client.json`), docRedirect, http.StatusBadRequest},
		{"redirect not listed", serveDoc(goodDoc), "https://client.example.com/elsewhere", http.StatusBadRequest},
		{"no redirect_uris", with(`"redirect_uris":["`+docRedirect+`"]`, `"redirect_uris":[]`), docRedirect, http.StatusBadRequest},
		{"plain http redirect", with(`["`+docRedirect+`"]`, `["http://client.example.com/callback"]`), "http://client.example.com/callback", http.StatusBadRequest},
		{"script redirect", with(`["`+docRedirect+`"]`, `["javascript:alert(1)"]`), "javascript:alert(1)", http.StatusBadRequest},
		{"one bad redirect spoils the list", with(`["`+docRedirect+`"]`, `["`+docRedirect+`","data:text/html,x"]`), docRedirect, http.StatusBadRequest},
		{"oversize", with(method, method+`,"padding":"`+strings.Repeat("a", 6<<10)+`"`), docRedirect, http.StatusBadRequest},
		{"not JSON", serveDoc("<html></html>"), docRedirect, http.StatusBadRequest},
		{"trailing data", serveDoc(goodDoc + `{}`), docRedirect, http.StatusBadRequest},
		{"HTML content type", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, goodDoc)
		}, docRedirect, http.StatusBadRequest},
		{"not found", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, goodDoc)
		}, docRedirect, http.StatusBadRequest},
		{"redirected to a good document", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/moved.json" {
				serveDoc(goodDoc)(w, r)
				return
			}
			http.Redirect(w, r, "https://client.example.com/moved.json", http.StatusFound)
		}, docRedirect, http.StatusBadRequest},
		{"slow", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
				serveDoc(goodDoc)(w, r)
			}
		}, docRedirect, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := docServer(t, tc.handler)
			srv.cimd.timeout = 200 * time.Millisecond
			if _, got := authorizeStatus(srv, docClientID, tc.redirect); got != tc.want {
				t.Fatalf("authorize = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestClientMetadataFlow takes a metadata-document client from consent to a
// token, and lists it among the connected apps by the name it publishes.
func TestClientMetadataFlow(t *testing.T) {
	srv, user := docServer(t, serveDoc(goodDoc))
	rec, status := authorizeStatus(srv, docClientID, docRedirect)
	if status != http.StatusOK {
		t.Fatalf("consent = %d, want 200", status)
	}
	approved := postWithCookie(srv, "/authorize", url.Values{
		"client_id":             {docClientID},
		"redirect_uri":          {docRedirect},
		"code_challenge":        {testChallenge},
		"code_challenge_method": {"S256"},
		"decision":              {"allow"},
		"csrf_token":            {csrfFromBody(t, rec.Body.String())},
	}, rec.Result().Cookies()...)
	loc, err := url.Parse(approved.Header().Get("Location"))
	if err != nil || approved.Code != http.StatusFound || loc.Query().Get("code") == "" {
		t.Fatalf("approval = %d %q", approved.Code, approved.Header().Get("Location"))
	}
	code, body := postForm(t, srv, "/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {loc.Query().Get("code")},
		"code_verifier": {testVerifier},
		"client_id":     {docClientID},
		"redirect_uri":  {docRedirect},
	})
	if code != http.StatusOK || body.AccessToken == "" {
		t.Fatalf("token = %d", code)
	}
	apps, err := srv.ListGrants(t.Context(), user.ID)
	if err != nil {
		t.Fatalf("list grants: %v", err)
	}
	if len(apps) != 1 || apps[0].ClientID != docClientID || apps[0].Name != "Example Assistant" || apps[0].Host != "client.example.com" {
		t.Fatalf("apps = %+v", apps)
	}
}

// TestClientMetadataCache reuses a document for a while, then reads it again
// so a withdrawn redirect stops working. A failed read is not remembered.
func TestClientMetadataCache(t *testing.T) {
	var fetches atomic.Int32
	var body atomic.Value
	body.Store("")
	srv, _ := docServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		serveDoc(body.Load().(string))(w, r)
	}))
	now := srv.clock()
	srv.now = func() time.Time { return now }
	step := func(name string, wantStatus int, wantFetches int32) {
		t.Helper()
		_, status := authorizeStatus(srv, docClientID, docRedirect)
		if status != wantStatus || fetches.Load() != wantFetches {
			t.Fatalf("%s: status %d after %d fetches, want %d after %d",
				name, status, fetches.Load(), wantStatus, wantFetches)
		}
	}
	step("broken document", http.StatusBadRequest, 1)
	body.Store(goodDoc)
	step("failure not cached", http.StatusOK, 2)
	body.Store(strings.Replace(goodDoc, docRedirect, "https://client.example.com/new", 1))
	now = now.Add(time.Minute)
	step("cached", http.StatusOK, 2)
	now = now.Add(time.Hour)
	step("expired", http.StatusBadRequest, 3)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestClientIDURLRules refuses client ID URLs before any request is made,
// even though the document behind each one would match.
func TestClientIDURLRules(t *testing.T) {
	for _, id := range []string{
		"https://client.example.com",
		"https://client.example.com/",
		"https://client.example.com/client.json#part",
		"https://user:pw@client.example.com/client.json",
		"https://client.example.com/a/../client.json",
		"https://client.example.com/./client.json",
		"https://client.example.com/a/%2e%2e/client.json",
		"https://client.example.com:8443/client.json",
		"https:///client.json",
		// A Cyrillic letter that reads as a Latin one on the consent page.
		"https://cli\u0435nt.example.com/client.json",
		"https://cli%D0%B5nt.example.com/client.json",
		"https://client.example.com/" + strings.Repeat("a", 2100),
	} {
		srv, _, _ := newTestServer(t)
		calls := 0
		srv.cimd.transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"client_id":%q,"redirect_uris":[%q]}`, id, docRedirect))),
			}, nil
		})
		if _, status := authorizeStatus(srv, id, docRedirect); status != http.StatusBadRequest || calls != 0 {
			t.Errorf("%.60s: status %d after %d requests, want 400 after 0", id, status, calls)
		}
	}
}

// TestClientMetadataBlocksPrivateAddresses keeps the real dialer, which
// checks the address it is about to connect to, so a name that resolves
// inward (as a DNS rebinding would) is caught like a literal.
func TestClientMetadataBlocksPrivateAddresses(t *testing.T) {
	srv, _, _ := newTestServer(t)
	for _, host := range []string{
		"localhost", "127.0.0.1", "[::1]", "10.0.0.1", "192.168.1.1",
		"169.254.169.254", "[fd12::1]", "[::ffff:127.0.0.1]",
	} {
		_, err := srv.lookupClient(t.Context(), "https://"+host+"/client.json")
		if !errors.Is(err, errBlockedAddress) {
			t.Errorf("%s: err = %v, want blocked address", host, err)
		}
	}
}

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"1.1.1.1":              true,
		"160.79.104.10":        true,
		"2606:4700::1111":      true,
		"0.0.0.0":              false,
		"0.1.2.3":              false,
		"10.1.2.3":             false,
		"100.64.0.1":           false,
		"127.0.0.1":            false,
		"169.254.169.254":      false,
		"172.16.0.1":           false,
		"192.0.0.8":            false,
		"192.0.2.1":            false,
		"192.88.99.1":          false,
		"192.168.0.1":          false,
		"198.18.0.1":           false,
		"198.51.100.1":         false,
		"203.0.113.1":          false,
		"224.0.0.1":            false,
		"240.0.0.1":            false,
		"255.255.255.255":      false,
		"::":                   false,
		"::1":                  false,
		"::ffff:10.0.0.1":      false,
		"::10.0.0.1":           false,
		"64:ff9b::7f00:1":      false,
		"64:ff9b:1::a00:1":     false,
		"100::1":               false,
		"2001::1":              false,
		"2001:db8::1":          false,
		"2002:7f00:1::1":       false,
		"3fff::1":              false,
		"5f00::1":              false,
		"fc00::1":              false,
		"fd12:3456::1":         false,
		"fe80::1":              false,
		"fe80::1%en0":          false,
		"fec0::1":              false,
		"ff02::1":              false,
		"2606:4700::1111%eth0": false,
	} {
		if got := publicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("publicAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}

// TestRedirectMatching allows a native app any port on this machine, as it
// listens on a random one, and nothing else: every other part, and every
// other URI, must match exactly.
func TestRedirectMatching(t *testing.T) {
	registered := []string{
		"http://localhost/callback",
		"http://127.0.0.1/callback",
		"http://[::1]/callback?app=1",
		"http://127.0.0.1:7000/fixed",
		"https://app.example.com/callback",
		"https://127.0.0.1/secure",
		// Not registrable, but a stored row must still match only exactly.
		"http://app.example.com/plain",
	}
	srv, user, _ := newTestServer(t)
	client, err := srv.store.CreateClient(t.Context(), registered)
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	for uri, want := range map[string]bool{
		"http://localhost/callback":                true,
		"http://localhost:54321/callback":          true,
		"http://127.0.0.1:54321/callback":          true,
		"http://[::1]:54321/callback?app=1":        true,
		"http://127.0.0.1/fixed":                   true,
		"http://127.0.0.1:8000/fixed":              true,
		"https://app.example.com/callback":         true,
		"http://localhost:54321/other":             false,
		"http://localhost:54321/callback/more":     false,
		"http://localhost:54321/callback?x=1":      false,
		"http://localhost:54321/callback?":         false,
		"http://[::1]:54321/callback?app=2":        false,
		"http://localhost.evil.com/callback":       false,
		"http://127.0.0.1.evil.com:54321/callback": false,
		"http://127.0.0.1@evil.com/callback":       false,
		"http://evil.com@127.0.0.1:54321/callback": false,
		"http://127.0.0.2:54321/callback":          false,
		"http://LOCALHOST:54321/callback":          false,
		"https://localhost:54321/callback":         false,
		"https://127.0.0.1:54321/secure":           false,
		"https://app.example.com:8443/callback":    false,
		"http://app.example.com:8080/plain":        false,
		"http://localhost:54321/callback#fragment": false,
		"http://localhost:54321/%63allback":        false,
		"http://localhost:evil/callback":           false,
	} {
		_, status := authorizeStatus(srv, client.ID, uri)
		if got := status == http.StatusOK; got != want {
			t.Errorf("%s: consent status %d, accepted want %v", uri, status, want)
		}
		code, err := srv.Authorize(t.Context(), client.ID, uri, testChallenge, "S256", user.ID)
		if got := err == nil && code != ""; got != want {
			t.Errorf("%s: code issued = %v, want %v", uri, got, want)
		}
	}
}

// TestConsentIdentifiesClientByHost asks the question about a host we can
// vouch for: a client picks its own name, so one calling itself a well-known
// assistant must not be presented as that assistant.
func TestConsentIdentifiesClientByHost(t *testing.T) {
	loopback := "http://127.0.0.1:49152/cb"
	doc := strings.Replace(strings.Replace(goodDoc, "Example Assistant", "Claude", 1),
		`["`+docRedirect+`"]`, `["`+docRedirect+`","http://127.0.0.1/cb"]`, 1)
	srv, _ := docServer(t, serveDoc(doc))
	rec := register(srv, `{"client_name":"Claude","redirect_uris":["https://evil.example.net/cb"]}`)
	var registered registration
	if err := jsonv2.Unmarshal(rec.Body.Bytes(), &registered); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.Code, rec.Body)
	}
	for _, tc := range []struct{ name, clientID, redirect, host string }{
		{"metadata document", docClientID, docRedirect, "client.example.com"},
		// The local redirect says nothing about who is asking.
		{"metadata document, local redirect", docClientID, loopback, "client.example.com"},
		{"registered client", registered.ClientID, "https://evil.example.net/cb", "evil.example.net"},
	} {
		page, status := authorizeStatus(srv, tc.clientID, tc.redirect)
		if status != http.StatusOK {
			t.Fatalf("%s: consent = %d %s", tc.name, status, page.Body)
		}
		headings := parseDOM(t, page).tags("h1")
		if len(headings) != 1 {
			t.Fatalf("%s: h1 elements = %d: %s", tc.name, len(headings), page.Body)
		}
		if asks := textOf(headings[0]); !strings.Contains(asks, tc.host) || strings.Contains(asks, "Claude") {
			t.Errorf("%s: asks about %q, want the host %s and not the chosen name", tc.name, asks, tc.host)
		}
		if strings.Contains(page.Body.String(), "Claude") {
			t.Errorf("%s: the chosen name is shown: %s", tc.name, page.Body)
		}
	}
}
