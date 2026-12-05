package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/hosted"
)

// runMainEnv makes the test binary act as the command itself.
const runMainEnv = "ROUTEMATE_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// serve --stdio answers a tool call over the process's own pipes. The call
// is for a point, which needs no backend.
func TestServeStdioAnswersAToolCall(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), os.Args[0], "serve", "--stdio")
	cmd.Env = append(os.Environ(), runMainEnv+"=1", apiKeyEnv+"=test-key",
		"HOME="+t.TempDir(), "XDG_CONFIG_HOME="+t.TempDir())
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).
		Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "find_places", Arguments: map[string]any{"query": "51.5,-0.12"}})
	if err != nil {
		t.Fatalf("find_places: %v", err)
	}
	answer, _ := result.StructuredContent.(map[string]any)
	if places, _ := answer["places"].([]any); result.IsError || len(places) != 1 {
		t.Errorf("find_places = %v (isError %v), want one place", result.StructuredContent, result.IsError)
	}
}

// admin is wired to the hosted admin commands: what one run sets, the next
// reads back.
func TestAdminSetsAndShowsTheSignUpCap(t *testing.T) {
	db := filepath.Join(t.TempDir(), "routemate.db")
	store, err := hosted.Open(db)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	admin := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"admin", "--db", db}, args...)...)
		cmd.Env = append(os.Environ(), runMainEnv+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("admin %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	admin("cap", "42")
	if got := admin("cap"); !strings.Contains(got, "42") {
		t.Errorf("cap = %q, want 42", got)
	}
}
