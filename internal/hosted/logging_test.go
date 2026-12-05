package hosted

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AlexanderTar/routemate-mcp/internal/logging"
)

// TestHostedDefaultLoggerIsRedactedJSON proves the logger the hosted
// server installs as the slog default writes handler lines as JSON with
// secrets scrubbed, the way every handler's slog call reaches the log.
func TestHostedDefaultLoggerIsRedactedJSON(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	SetupLogging(&buf)
	slog.Error("page failed", "page", "signin", "error", "token=live-secret-value")
	line := strings.TrimSpace(buf.String())
	var logged map[string]any
	if err := json.Unmarshal([]byte(line), &logged); err != nil {
		t.Fatalf("default log line is not JSON: %v (%q)", err, line)
	}
	if strings.Contains(line, "live-secret-value") {
		t.Fatalf("default log line leaks the secret: %q", line)
	}
}

// In-flight secrets (OAuth state and challenges, checkout sessions) and
// nested URLs (next, pending) must never reach the request log: auth and
// billing routes log the path only, while other routes keep their scrubbed
// query so the log keeps which call ran.
func TestLogRequestsDropsAuthAndBillingQueries(t *testing.T) {
	var buf bytes.Buffer
	logger := logging.New(&buf)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	serve := func(target string) string {
		t.Helper()
		buf.Reset()
		req := httptest.NewRequest(http.MethodGet, "https://routemate.city"+target, nil)
		rec := httptest.NewRecorder()
		LogRequests(logger, ok).ServeHTTP(rec, req)
		return strings.TrimSpace(buf.String())
	}
	decode := func(t *testing.T, line string) map[string]any {
		t.Helper()
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("log line is not JSON: %v (%q)", err, line)
		}
		return decoded
	}

	pathOnly := map[string]string{
		"/authorize?client_id=https%3A%2F%2Fclient.example&code_challenge=C1CHALLENGE&code_challenge_method=S256&state=S1STATE": "/authorize",
		"/signin?next=%2Fauthorize%3Fstate%3DS2STATE%26code%3DC2CODE":                                                           "/signin",
		"/signin/sent?next=%2Fauthorize%3Fstate%3DS3STATE&sent=1":                                                               "/signin/sent",
		"/signin/google/callback?code=C4CODE&state=rm_idp_S4STATE":                                                              "/signin/google/callback",
		"/signin/email/complete?token=T5TOKEN":                                                                                  "/signin/email/complete",
		"/billing/return?pending=%2Fauthorize%3Fstate%3DS6STATE&session_id=cs_test_S6SESSION":                                   "/billing/return",
		"/billing/cancelled?session_id=cs_test_S7SESSION":                                                                       "/billing/cancelled",
	}
	sentinels := []string{
		"S1STATE", "C1CHALLENGE", "S2STATE", "C2CODE", "S3STATE",
		"C4CODE", "S4STATE", "T5TOKEN", "S6STATE", "S6SESSION", "S7SESSION",
	}
	for target, wantPath := range pathOnly {
		line := serve(target)
		if got := decode(t, line)["path"]; got != wantPath {
			t.Errorf("GET %s logs path %v, want %s", target, got, wantPath)
		}
		for _, sentinel := range sentinels {
			if strings.Contains(line, sentinel) {
				t.Errorf("GET %s log carries %q: %q", target, sentinel, line)
			}
		}
	}

	line := serve("/apps?foo=bar&token=LIVESECRET")
	if got := decode(t, line)["path"]; got != "/apps?foo=bar&token=[redacted]" {
		t.Errorf("other routes log path %v, want the scrubbed query kept", got)
	}
	if strings.Contains(line, "LIVESECRET") {
		t.Errorf("token value reached the log: %q", line)
	}
	if !strings.Contains(line, "foo=bar") {
		t.Errorf("other routes lost their query: %q", line)
	}
}

// TestLogRequestsFlushesSSE proves the request-logging middleware lets an
// SSE handler flush: the response controller must reach the flusher
// through the status recorder.
func TestLogRequestsFlushesSSE(t *testing.T) {
	var flushErr error
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flushErr = http.NewResponseController(w).Flush()
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://routemate.city/mcp", nil)
	LogRequests(logging.New(&bytes.Buffer{}), next).ServeHTTP(rec, req)
	if flushErr != nil {
		t.Fatalf("Flush through LogRequests: %v", flushErr)
	}
}
