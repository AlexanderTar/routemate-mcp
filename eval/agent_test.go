package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, time.December, 3, 11, 0, 0, 0, time.UTC)

// scriptedModel is a completions endpoint that asks for the given tool
// calls one at a time and keeps what it was sent.
func scriptedModel(t *testing.T, calls [][2]string, seen *[]string) *httptest.Server {
	t.Helper()
	turn := 0
	conversation := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request: %v", err)
		}
		if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer model-key" {
			t.Errorf("request %s with authorization %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		// The endpoint routes by conversation: one id, kept throughout.
		id := r.Header.Get("X-Opencode-Session")
		if id == "" || conversation != "" && id != conversation {
			t.Errorf("session id = %q after %q, want one stable id", id, conversation)
		}
		conversation = id
		*seen = append(*seen, string(body))
		message := map[string]any{"role": "assistant", "content": "done"}
		if turn < len(calls) {
			message = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "call-1", "type": "function",
				"function": map[string]any{"name": calls[turn][0], "arguments": calls[turn][1]},
			}}}
		}
		turn++
		if err := json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": message}}}); err != nil {
			t.Errorf("answering: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// The model's tool calls reach the real server over recorded data, and what
// comes back is both recorded and handed to the model.
func TestPlayRunsToolCallsAgainstTheServer(t *testing.T) {
	var seen []string
	endpoint := scriptedModel(t, [][2]string{
		{"plan_journey", `{"from":"King's Cross St. Pancras","to":"Canary Wharf","depart_at":"2026-12-03T11:19"}`},
		{"no_such_tool", `{}`},
		{submitTool, `{"option_id":"A","depart":"11:19","reply":"take A"}`},
	}, &seen)
	session, err := startSession(t.Context(), Scenario{
		Now:     testNow,
		Journey: "j_kx_cw.json",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	got, err := Model{BaseURL: endpoint.URL, Key: "model-key", Name: "scripted", HTTP: endpoint.Client()}.
		Play(t.Context(), session, Scenario{Task: "Plan my trip.", Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer == nil || got.Answer.OptionID != "A" || got.Answer.Reply != "take A" {
		t.Fatalf("answer = %+v, want option A", got.Answer)
	}
	if len(got.Calls) != 2 {
		t.Fatalf("calls = %+v, want the plan and the unknown tool", got.Calls)
	}
	plan := got.Calls[0]
	if options, _ := plan.Result["options"].([]any); plan.Error != "" || len(options) == 0 || plan.Tokens == 0 {
		t.Errorf("plan call = error %q, %d tokens, result %v; want options", plan.Error, plan.Tokens, plan.Result)
	}
	if got.Calls[1].Error == "" {
		t.Errorf("unknown tool call recorded no error")
	}
	if len(seen) != 3 {
		t.Fatalf("model was asked %d times, want 3", len(seen))
	}
	if !strings.Contains(seen[1], "route_token") {
		t.Errorf("the second request does not carry the plan answer back to the model")
	}
}

func TestPlayStopsWhenTheModelOnlyTalks(t *testing.T) {
	var seen []string
	endpoint := scriptedModel(t, nil, &seen)
	session, err := startSession(t.Context(), Scenario{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	got, err := Model{BaseURL: endpoint.URL, Key: "model-key", Name: "scripted", HTTP: endpoint.Client()}.
		Play(t.Context(), session, Scenario{Task: "Plan my trip.", Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	// It is reminded once to submit, then the scenario ends unanswered.
	if got.Answer != nil || len(seen) != 2 {
		t.Errorf("answer = %+v after %d requests, want none after 2", got.Answer, len(seen))
	}
}
