package hosted

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCPRequests logs one privacy-safe line per MCP method call: the method,
// how long it ran and how it ended. For tools/call it also names the tool,
// checked against the registered names so an attacker-chosen string cannot
// inject into the log. Arguments, places, route tokens, results and user ids
// are never logged; a long-lived stream (such as subscriptions/listen) shows
// up honestly as one line with the stream's whole lifetime.
func MCPRequests(logger *slog.Logger, tools []string) mcp.Middleware {
	known := make(map[string]bool, len(tools))
	for _, name := range tools {
		known[name] = true
	}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			start := time.Now()
			result, err := next(ctx, method, req)
			attrs := []slog.Attr{
				slog.String("method", method),
			}
			if method == "tools/call" {
				attrs = append(attrs, slog.String("tool", toolName(req, known)))
			}
			attrs = append(attrs, slog.Int64("duration_ms", time.Since(start).Milliseconds()))
			switch {
			case err != nil:
				attrs = append(attrs, slog.String("outcome", "error"))
				// The code only: messages can echo inputs.
				var wireErr *jsonrpc.Error
				if errors.As(err, &wireErr) && wireErr != nil {
					attrs = append(attrs, slog.Int64("code", wireErr.Code))
				}
			case isToolError(result):
				attrs = append(attrs, slog.String("outcome", "tool_error"))
			default:
				attrs = append(attrs, slog.String("outcome", "ok"))
			}
			logger.LogAttrs(ctx, slog.LevelInfo, "mcp", attrs...)
			return result, err
		}
	}
}

// AddMCPMiddleware puts production's receiving middleware on server: the
// privacy-safe MCP log line outside the tool-call gates, so refused calls
// are logged with their outcome too. The command and the test mount share
// it so they cannot drift apart.
func (s *Server) AddMCPMiddleware(server *mcp.Server, logger *slog.Logger, tools []string) {
	server.AddReceivingMiddleware(MCPRequests(logger, tools), s.ToolCalls())
}

// toolName is the tools/call tool when it is one of the registered names,
// and unknown otherwise.
func toolName(req mcp.Request, known map[string]bool) string {
	if req == nil || !mcp.HasParams(req) {
		return "unknown"
	}
	params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
	if !ok || params == nil {
		return "unknown"
	}
	if known[params.Name] {
		return params.Name
	}
	return "unknown"
}

// isToolError reports a tool answer the agent reads as a failure.
func isToolError(result mcp.Result) bool {
	call, ok := result.(*mcp.CallToolResult)
	return ok && call != nil && call.IsError
}
