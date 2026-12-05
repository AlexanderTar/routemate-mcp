package hosted

import (
	"net/http"

	jsonv2 "encoding/json/v2"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// authServerMetadata is the RFC 8414 document. The SDK's type always emits
// jwks_uri, which an opaque-token server has no value for.
type authServerMetadata struct {
	Issuer                                 string   `json:"issuer"`
	AuthorizationEndpoint                  string   `json:"authorization_endpoint"`
	TokenEndpoint                          string   `json:"token_endpoint"`
	RevocationEndpoint                     string   `json:"revocation_endpoint"`
	RegistrationEndpoint                   string   `json:"registration_endpoint"`
	ResponseTypesSupported                 []string `json:"response_types_supported"`
	GrantTypesSupported                    []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported          []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported      []string `json:"token_endpoint_auth_methods_supported"`
	RevocationEndpointAuthMethodsSupported []string `json:"revocation_endpoint_auth_methods_supported"`
	ClientIDMetadataDocumentSupported      bool     `json:"client_id_metadata_document_supported"`
	IssParameterSupported                  bool     `json:"authorization_response_iss_parameter_supported"`
}

// addDiscoveryRoutes mounts the discovery documents. Their URLs derive from
// the configured issuer, never from the request. The protected resource
// metadata answers at the path the 401 challenge names and at the
// resource-suffixed path clients try first. There is no OpenID
// configuration: this is not an OpenID provider, so that probe gets a 404
// and clients use the OAuth metadata.
func (s *Server) addDiscoveryRoutes(mux *http.ServeMux) {
	issuer := s.issuer()
	resource := auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               issuer + "/mcp",
		AuthorizationServers:   []string{issuer},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "RouteMate",
	})
	mux.Handle("/.well-known/oauth-protected-resource", resource)
	mux.Handle("/.well-known/oauth-protected-resource/mcp", resource)
	mux.Handle("/.well-known/oauth-authorization-server", publicDocument(authServerMetadata{
		Issuer:                                 issuer,
		AuthorizationEndpoint:                  issuer + "/authorize",
		TokenEndpoint:                          issuer + "/token",
		RevocationEndpoint:                     issuer + "/revoke",
		RegistrationEndpoint:                   issuer + "/register",
		ResponseTypesSupported:                 []string{"code"},
		GrantTypesSupported:                    []string{"authorization_code", "refresh_token"},
		CodeChallengeMethodsSupported:          []string{"S256"},
		TokenEndpointAuthMethodsSupported:      []string{"none"},
		RevocationEndpointAuthMethodsSupported: []string{"none"},
		ClientIDMetadataDocumentSupported:      true,
		IssParameterSupported:                  true,
	}))
}

// publicDocument serves discovery metadata, readable from any origin.
func publicDocument(doc any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Content-Type, MCP-Protocol-Version")
		switch r.Method {
		case http.MethodOptions:
			w.WriteHeader(http.StatusNoContent)
		case http.MethodGet:
			h.Set("Content-Type", "application/json")
			_ = jsonv2.MarshalWrite(w, doc)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}
}
