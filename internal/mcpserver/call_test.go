package mcpserver

import (
	json "encoding/json/v2"
	"reflect"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// reply is one tool answer as the agent receives it.
type reply struct {
	structured map[string]any
	text       string
	isError    bool
}

func call(t *testing.T, session *mcp.ClientSession, name string, args any) reply {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("calling %s: %v", name, err)
	}
	out := reply{isError: result.IsError}
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			out.text += text.Text
		}
	}
	// The client keeps numbers as json.Number; decode again so they read
	// as the numbers they are.
	if result.StructuredContent != nil {
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatalf("%s structured content: %v", name, err)
		}
		if err := json.Unmarshal(raw, &out.structured); err != nil {
			t.Fatalf("%s structured content: %v", name, err)
		}
	}
	return out
}

// answered calls a tool that must succeed and checks the contract every
// answer keeps: it matches the listed output schema, its text is the same
// JSON, and it carries the envelope.
func answered(t *testing.T, session *mcp.ClientSession, name string, args any) map[string]any {
	t.Helper()
	got := call(t, session, name, args)
	if got.isError {
		t.Fatalf("%s failed: %s", name, got.text)
	}
	validateOutput(t, session, name, got.structured)
	var fromText map[string]any
	if err := json.Unmarshal([]byte(got.text), &fromText); err != nil {
		t.Fatalf("%s text is not JSON: %v", name, err)
	}
	if !reflect.DeepEqual(fromText, got.structured) {
		t.Errorf("%s text and structured content differ", name)
	}
	for _, field := range []string{"attribution", "retrieved_at", "confidence"} {
		if value, _ := got.structured[field].(string); value == "" {
			t.Errorf("%s has no %s", name, field)
		}
	}
	if minutes, _ := got.structured["valid_for_minutes"].(float64); minutes <= 0 {
		t.Errorf("%s valid_for_minutes = %v, want positive", name, got.structured["valid_for_minutes"])
	}
	return got.structured
}

func validateOutput(t *testing.T, session *mcp.ClientSession, name string, output map[string]any) {
	t.Helper()
	for _, tool := range listTools(t, session) {
		if tool.Name != name {
			continue
		}
		raw, err := json.Marshal(tool.OutputSchema)
		if err != nil {
			t.Fatalf("%s schema: %v", name, err)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("%s schema: %v", name, err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatalf("%s schema: %v", name, err)
		}
		if err := resolved.Validate(output); err != nil {
			t.Errorf("%s output does not match its schema: %v", name, err)
		}
		return
	}
	t.Fatalf("%s is not listed", name)
}

// objects reads a list of JSON objects from a decoded answer.
func objects(value any) []map[string]any {
	list, _ := value.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		object, _ := item.(map[string]any)
		out = append(out, object)
	}
	return out
}
