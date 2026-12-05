package hosted

import (
	"context"
	"net/http"
	"time"

	jsonv2 "encoding/json/v2"
)

// Dynamic Client Registration (RFC 7591), the fallback for clients that
// publish no metadata document. Anyone may call it, so what one caller can
// store is bounded.
const (
	registerMaxBytes = 8 << 10
	// ponytail: one limit for everybody, so a flood delays other new
	// registrations for an hour (metadata-document clients are unaffected)
	// and unused rows are never pruned; limit by address and prune if abused.
	registerPerHour = 100
)

// registrationResponse is the RFC 7591 section 3.2.1 body. There is no
// secret: every client is public and proves itself with PKCE.
type registrationResponse struct {
	ClientID      string   `json:"client_id"`
	IssuedAt      int64    `json:"client_id_issued_at"`
	ClientName    string   `json:"client_name,omitempty"`
	RedirectURIs  []string `json:"redirect_uris"`
	AuthMethod    string   `json:"token_endpoint_auth_method"`
	GrantTypes    []string `json:"grant_types"`
	ResponseTypes []string `json:"response_types"`
}

func (s *Server) serveRegister(w http.ResponseWriter, r *http.Request) {
	var req clientMetadata
	if err := jsonv2.UnmarshalRead(http.MaxBytesReader(w, r.Body, registerMaxBytes), &req); err != nil || !req.publicClient() {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata")
		return
	}
	if !validRedirectURIs(req.RedirectURIs) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri")
		return
	}
	now := s.store.now().UTC()
	recent, err := s.store.registrationsSince(r.Context(), now.Add(-time.Hour))
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if recent >= registerPerHour {
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable")
		return
	}
	id, name := "client_"+newID(), displayName(req.ClientName)
	if err := s.store.saveClient(r.Context(), id, name, req.RedirectURIs); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	noStore(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = jsonv2.MarshalWrite(w, registrationResponse{
		ClientID:      id,
		IssuedAt:      now.Unix(),
		ClientName:    name,
		RedirectURIs:  req.RedirectURIs,
		AuthMethod:    "none",
		GrantTypes:    []string{"authorization_code", "refresh_token"},
		ResponseTypes: []string{"code"},
	})
}

// sortableTime is RFC 3339 at a fixed width, so text order is time order
// (RFC3339Nano trims zeros, which puts ".5Z" before "Z").
const sortableTime = "2006-01-02T15:04:05.000000000Z07:00"

// registrationsSince counts dynamically registered clients, which have our
// own ids, created after since.
func (s *Store) registrationsSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM oauth_clients WHERE client_id GLOB 'client_*' AND created_at > ?`,
		since.Format(sortableTime)).Scan(&n)
	return n, err
}
