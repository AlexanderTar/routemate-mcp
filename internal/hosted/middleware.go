package hosted

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
)

// AuthInfo is the identity a live access token carries downstream.
type AuthInfo struct {
	UserID   string
	ClientID string
}

// authKey carries the AuthInfo through a request context.
type authKey struct{}

// verifier checks a bearer token against the store for the SDK middleware.
// Only live access tokens and unrevoked API keys pass; it returns the user
// and client for the MCP server's tool handlers through the SDK TokenInfo.
func (s *Server) verifier() auth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		token = strings.TrimSpace(token)
		if strings.HasPrefix(token, apiKeyPrefix) {
			return s.verifyAPIKey(ctx, token)
		}
		stored, err := s.store.GetToken(ctx, hashSecret(token))
		if err != nil {
			return nil, fmt.Errorf("hosted: bearer: %w", auth.ErrInvalidToken)
		}
		if stored.Kind != TokenAccess || stored.RevokedAt != nil {
			return nil, fmt.Errorf("hosted: bearer: %w", auth.ErrInvalidToken)
		}
		if s.clock().UTC().After(stored.ExpiresAt) {
			return nil, fmt.Errorf("hosted: bearer expired: %w", auth.ErrInvalidToken)
		}
		return &auth.TokenInfo{
			Expiration: stored.ExpiresAt,
			UserID:     stored.UserID,
			Extra: map[string]any{
				"user_id":   stored.UserID,
				"client_id": stored.ClientID,
			},
		}, nil
	}
}

// RequireAuth gates a handler behind a live access token or API key using
// the MCP SDK's bearer middleware. It is generic over any http.Handler:
// tests wrap a stub, and the hosted end-to-end package wraps the real MCP
// server. Refresh tokens and unknown values do not pass. Failures answer
// 401 with a WWW-Authenticate challenge naming the protected resource
// metadata.
func (s *Server) RequireAuth(next http.Handler) http.Handler {
	return auth.RequireBearerToken(s.verifier(),
		&auth.RequireBearerTokenOptions{ResourceMetadataURL: s.resourceMetadataURL()})(next)
}

// AuthOf returns the identity RequireAuth attached to a request. It reads
// the SDK TokenInfo first and falls back to the legacy context key.
func AuthOf(r *http.Request) (AuthInfo, bool) {
	if ti := auth.TokenInfoFromContext(r.Context()); ti != nil {
		clientID, _ := ti.Extra["client_id"].(string)
		if clientID == "" {
			clientID, _ = ti.Extra["clientID"].(string)
		}
		return AuthInfo{UserID: ti.UserID, ClientID: clientID}, true
	}
	info, ok := r.Context().Value(authKey{}).(AuthInfo)
	return info, ok
}

// scrubbedQueryKeys are query parameters whose values never reach the log:
// presented secrets on one side, places and coordinates on the other.
var scrubbedQueryKeys = []string{
	"code", "access_token", "refresh_token", "id_token", "token",
	"client_secret", "app_key", "api_key", "apikey", "key", "secret",
	"password", "authorization", "bearer",
	"from", "to", "origin", "destination", "place", "address",
	"query", "q", "near", "stop", "stoppoint", "station",
	"location", "postcode", "zip", "lat", "latitude", "lon", "lng",
	"long", "longitude", "coords", "coordinates", "via",
}

// coordPair matches decimal coordinate pairs wherever they hide.
var coordPair = regexp.MustCompile(`-?\d{1,3}\.\d+\s*,\s*-?\d{1,3}\.\d+`)

// scrubURI returns the request URI with secret, place and coordinate values
// replaced. Unknown parameters stay, so the log keeps which call ran.
func scrubURI(uri string) string {
	path, query, hasQuery := strings.Cut(uri, "?")
	path = coordPair.ReplaceAllString(path, "[coordinates]")
	if !hasQuery {
		return path
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return path + "?[redacted]"
	}
	for key := range values {
		if slices.Contains(scrubbedQueryKeys, strings.ToLower(key)) {
			values[key] = []string{"[redacted]"}
			continue
		}
		for i, v := range values[key] {
			values[key][i] = coordPair.ReplaceAllString(v, "[coordinates]")
		}
	}
	return path + "?" + values.Encode()
}

// statusRecorder captures the response status for the request log.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap exposes the underlying writer, so http.NewResponseController can
// reach the flusher through the logging middleware and /mcp SSE responses
// stream instead of buffering to the end of the handler.
func (w *statusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// logPath is the request path that reaches the log. Auth and billing routes
// log the path only: they carry in-flight secrets (OAuth state and
// challenges, checkout sessions) or nest whole URLs with their own queries
// (next, pending), which no top-level key list can scrub.
func logPath(r *http.Request) string {
	path := r.URL.Path
	if path == "/authorize" || path == "/signin" ||
		strings.HasPrefix(path, "/signin/") || strings.HasPrefix(path, "/billing/") {
		return coordPair.ReplaceAllString(path, "[coordinates]")
	}
	return scrubURI(r.URL.RequestURI())
}

// LogRequests logs each request with tokens, keys, places and coordinates
// scrubbed out. Only the method, the scrubbed path and the outcome reach
// the log; headers (including Authorization) are never logged. Auth and
// billing routes log the path only.
func LogRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		logger.Info("request",
			"method", r.Method,
			"path", logPath(r),
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}
