package hosted

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	jsonv2 "encoding/json/v2"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// getJSON fetches path from the server under a foreign Host and decodes the
// body, so a document that followed the request would show it.
func getJSON(t *testing.T, srv *Server, path string, out any) http.Header {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "https://evil.example.com"+path, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", path, rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("GET %s content type = %q", path, got)
	}
	if err := jsonv2.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return rec.Header()
}

// TestProtectedResourceMetadata serves RFC 9728 metadata at the path the 401
// challenge names and at the resource-suffixed path clients try first.
func TestProtectedResourceMetadata(t *testing.T) {
	srv, _, _ := newTestServer(t)
	for _, path := range []string{
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/mcp",
	} {
		var got oauthex.ProtectedResourceMetadata
		h := getJSON(t, srv, path, &got)
		if got.Resource != "https://auth.example.com/mcp" {
			t.Errorf("%s resource = %q", path, got.Resource)
		}
		if !slices.Equal(got.AuthorizationServers, []string{"https://auth.example.com"}) {
			t.Errorf("%s authorization_servers = %v", path, got.AuthorizationServers)
		}
		if !slices.Equal(got.BearerMethodsSupported, []string{"header"}) {
			t.Errorf("%s bearer_methods_supported = %v", path, got.BearerMethodsSupported)
		}
		if h.Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("%s is not readable cross-origin", path)
		}
	}
}

// TestAuthorizationServerMetadata serves RFC 8414 metadata whose endpoints
// all sit on the configured issuer and answer something other than 404.
func TestAuthorizationServerMetadata(t *testing.T) {
	srv, _, _ := newTestServer(t)
	var got oauthex.AuthServerMeta
	h := getJSON(t, srv, "/.well-known/oauth-authorization-server", &got)
	if got.Issuer != "https://auth.example.com" {
		t.Errorf("issuer = %q", got.Issuer)
	}
	for name, endpoint := range map[string]struct{ got, path string }{
		"authorization_endpoint": {got.AuthorizationEndpoint, "/authorize"},
		"token_endpoint":         {got.TokenEndpoint, "/token"},
		"revocation_endpoint":    {got.RevocationEndpoint, "/revoke"},
		"registration_endpoint":  {got.RegistrationEndpoint, "/register"},
	} {
		if endpoint.got != got.Issuer+endpoint.path {
			t.Errorf("%s = %q", name, endpoint.got)
		}
	}
	for name, list := range map[string]struct{ got, want []string }{
		"response_types_supported": {got.ResponseTypesSupported, []string{"code"}},
		"grant_types_supported":    {got.GrantTypesSupported, []string{"authorization_code", "refresh_token"}},
		// plain must never be offered.
		"code_challenge_methods_supported":      {got.CodeChallengeMethodsSupported, []string{"S256"}},
		"token_endpoint_auth_methods_supported": {got.TokenEndpointAuthMethodsSupported, []string{"none"}},
	} {
		if !slices.Equal(list.got, list.want) {
			t.Errorf("%s = %v, want %v", name, list.got, list.want)
		}
	}
	if !got.AuthorizationResponseIssParameterSupported {
		t.Error("iss response parameter not advertised")
	}
	if !got.ClientIDMetadataDocumentSupported {
		t.Error("client ID metadata documents not advertised")
	}
	if h.Get("Access-Control-Allow-Origin") != "*" {
		t.Error("not readable cross-origin")
	}
}

// TestDiscoveryRoutes covers the preflight a browser client sends, and the
// OpenID document ChatGPT probes: this is not an OpenID provider, so it says
// there is none and the client uses the OAuth metadata.
func TestDiscoveryRoutes(t *testing.T) {
	srv, _, _ := newTestServer(t)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodOptions, "/.well-known/oauth-authorization-server", http.StatusNoContent},
		{http.MethodOptions, "/.well-known/oauth-protected-resource", http.StatusNoContent},
		{http.MethodPost, "/.well-known/oauth-authorization-server", http.StatusMethodNotAllowed},
		{http.MethodGet, "/.well-known/openid-configuration", http.StatusNotFound},
		{http.MethodGet, "/.well-known/openid-configuration/mcp", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(tc.method, "https://auth.example.com"+tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}
}
