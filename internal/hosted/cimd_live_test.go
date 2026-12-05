//go:build live

package hosted

import "testing"

// TestLiveClientMetadata reads the documents the assistants publish today
// through the guarded transport, and connects each at one of its redirects.
func TestLiveClientMetadata(t *testing.T) {
	srv, user, _ := newTestServer(t)
	for id, redirect := range map[string]string{
		"https://claude.ai/oauth/mcp-oauth-client-metadata":   "https://claude.ai/api/mcp/auth_callback",
		"https://claude.ai/oauth/claude-code-client-metadata": "http://localhost:54321/callback",
		"https://chatgpt.com/oauth/client.json":               "https://chatgpt.com/connector_platform_oauth_redirect",
	} {
		code, err := srv.Authorize(t.Context(), id, redirect, testChallenge, "S256", user.ID)
		if err != nil || code == "" {
			t.Errorf("%s: %v", id, err)
		}
	}
}
