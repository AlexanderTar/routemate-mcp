package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// maxTurns bounds one scenario, loosely: assistants' own clients allow
// long chains of tool calls.
const maxTurns = 20

// Model is a chat model behind an OpenAI-style completions endpoint.
type Model struct {
	BaseURL string
	Key     string
	Name    string
	HTTP    *http.Client
}

// reply is the assistant message of one completion, kept whole so it goes
// back to the model exactly as it came (some want their reasoning back).
type reply struct {
	raw       jsontext.Value
	content   string
	toolCalls []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
}

// submit is the harness's own tool for the final answer.
var submit = map[string]any{
	"name":        submitTool,
	"description": "Give your final answer to the user. Call this once, when you have decided.",
	"parameters": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"option_id": map[string]any{"type": "string", "description": "id of the plan_journey option you recommend, when the task is about choosing a route"},
			"depart":    map[string]any{"type": "string", "description": "that option's departure time, HH:MM"},
			"reply":     map[string]any{"type": "string", "description": "your answer to the user, in the form the task asks for"},
		},
		"required": []string{"reply"},
	},
}

// Play lets the model work on task with the server's tools until it
// submits an answer or runs out of turns.
func (m Model) Play(ctx context.Context, session *mcp.ClientSession, scenario Scenario) (Transcript, error) {
	var got Transcript
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		return got, err
	}
	functions := []any{map[string]any{"type": "function", "function": submit}}
	for _, tool := range listed.Tools {
		functions = append(functions, map[string]any{"type": "function", "function": map[string]any{
			"name": tool.Name, "description": tool.Description, "parameters": tool.InputSchema,
		}})
	}
	// As an assistant's client does: the date and time, then what the
	// server says about itself.
	system := fmt.Sprintf("You are the user's personal assistant. It is now %s, London time. "+
		"Use the tools to find out what you need, never your own knowledge of the network, then call %s.\n\nTool server instructions: %s",
		scenario.Now.In(ref.London()).Format("Monday 2 January 2006, 15:04"), submitTool, session.InitializeResult().Instructions)
	messages := []any{
		map[string]string{"role": "system", "content": system},
		map[string]string{"role": "user", "content": scenario.Task},
	}
	reminded := false
	// One id for the whole conversation, which the endpoint routes by.
	conversation := rand.Text()
	for range maxTurns {
		said, usage, err := m.complete(ctx, conversation, messages, functions)
		got.PromptTokens += usage.Prompt
		got.CompletionTokens += usage.Completion
		if err != nil {
			return got, err
		}
		messages = append(messages, said.raw)
		if len(said.toolCalls) == 0 {
			got.Said = said.content
			if reminded {
				break
			}
			reminded = true
			messages = append(messages, map[string]string{"role": "user", "content": "Call " + submitTool + " with your answer."})
			continue
		}
		for _, call := range said.toolCalls {
			var args map[string]any
			argsErr := json.Unmarshal([]byte(call.Function.Arguments), &args)
			if call.Function.Name == submitTool && argsErr == nil {
				got.Answer = &Answer{OptionID: text(args["option_id"]), Depart: text(args["depart"]), Reply: text(args["reply"])}
				return got, nil
			}
			done := Call{Tool: call.Function.Name, Args: args}
			said := callTool(ctx, session, &done, argsErr)
			got.Calls = append(got.Calls, done)
			messages = append(messages, map[string]string{"role": "tool", "tool_call_id": call.ID, "content": said})
		}
	}
	return got, ctx.Err()
}

func text(value any) string {
	s, _ := value.(string)
	return s
}

// callTool runs one call on the server, records it and returns what the
// model is told.
func callTool(ctx context.Context, session *mcp.ClientSession, call *Call, argsErr error) string {
	if argsErr != nil {
		call.Error = "arguments are not a JSON object"
		return call.Error
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: call.Tool, Arguments: call.Args})
	if err != nil {
		call.Error = err.Error()
		return call.Error
	}
	var said strings.Builder
	for _, content := range result.Content {
		if part, ok := content.(*mcp.TextContent); ok {
			said.WriteString(part.Text)
		}
	}
	call.Tokens = said.Len() / 4
	if result.IsError {
		call.Error = said.String()
		return call.Error
	}
	if err := json.Unmarshal([]byte(said.String()), &call.Result); err != nil {
		call.Error = "answer is not a JSON object"
	}
	return said.String()
}

type usage struct {
	Prompt     int `json:"prompt_tokens"`
	Completion int `json:"completion_tokens"`
}

// errUnauthorised is a refused key: nothing else will work either.
var errUnauthorised = errors.New("the model endpoint refused the key (401)")

// complete asks for one completion, retrying while the endpoint is busy.
func (m Model) complete(ctx context.Context, conversation string, messages, functions []any) (reply, usage, error) {
	body, err := json.Marshal(map[string]any{"model": m.Name, "messages": messages, "tools": functions})
	if err != nil {
		return reply{}, usage{}, err
	}
	for attempt := 1; ; attempt++ {
		status, answer, wait, err := m.post(ctx, conversation, body)
		busy := err != nil || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
		if busy && attempt < 5 && ctx.Err() == nil {
			select {
			case <-time.After(max(wait, time.Duration(attempt)*2*time.Second)):
				continue
			case <-ctx.Done():
				return reply{}, usage{}, ctx.Err()
			}
		}
		switch {
		case err != nil:
			return reply{}, usage{}, err
		case status == http.StatusUnauthorized:
			return reply{}, usage{}, errUnauthorised
		case status != http.StatusOK:
			said := strings.ReplaceAll(string(answer[:min(len(answer), 300)]), m.Key, "[key]")
			return reply{}, usage{}, fmt.Errorf("model %s: HTTP %d: %s", m.Name, status, said)
		}
		return parseReply(answer)
	}
}

func (m Model) post(ctx context.Context, conversation string, body []byte) (int, []byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return 0, nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.Key)
	req.Header.Set("User-Agent", "routemate-eval/1")
	req.Header.Set("X-Opencode-Session", conversation)
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return 0, nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
	return resp.StatusCode, answer, time.Duration(min(seconds, 60)) * time.Second, err
}

func parseReply(body []byte) (reply, usage, error) {
	var answered struct {
		Choices []struct {
			Message jsontext.Value `json:"message"`
		} `json:"choices"`
		Usage usage `json:"usage"`
	}
	if err := json.Unmarshal(body, &answered); err != nil || len(answered.Choices) == 0 {
		return reply{}, answered.Usage, fmt.Errorf("unreadable completion: %v", err)
	}
	said := reply{raw: answered.Choices[0].Message}
	var message struct {
		Content   jsontext.Value `json:"content"`
		ToolCalls jsontext.Value `json:"tool_calls"`
	}
	if err := json.Unmarshal(said.raw, &message); err != nil {
		return said, answered.Usage, fmt.Errorf("unreadable message: %w", err)
	}
	// Content is a string, or null while the model is calling tools.
	_ = json.Unmarshal(message.Content, &said.content)
	if len(message.ToolCalls) > 0 {
		if err := json.Unmarshal(message.ToolCalls, &said.toolCalls); err != nil {
			return said, answered.Usage, fmt.Errorf("unreadable tool calls: %w", err)
		}
	}
	return said, answered.Usage, nil
}
