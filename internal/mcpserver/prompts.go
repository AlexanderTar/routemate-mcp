package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Prompts are ready-made questions a client can offer, often as slash
// commands. Each fills one user message that asks the assistant to use the
// tools. README's "Example prompts" section names them; a test keeps the
// two lists the same.
type prompt struct {
	name, title, description string
	arguments                []*mcp.PromptArgument
	// message writes the question from the arguments given, blank ones
	// removed and required ones present.
	message func(args map[string]string) (string, error)
}

func argument(name, description string) *mcp.PromptArgument {
	return &mcp.PromptArgument{Name: name, Description: description}
}

func required(name, description string) *mcp.PromptArgument {
	return &mcp.PromptArgument{Name: name, Description: description, Required: true}
}

var prompts = []prompt{
	{
		name: "plan_trip", title: "Plan a trip",
		description: "Route options between two places, with the problems on each leg.",
		arguments: []*mcp.PromptArgument{
			required("from", "where you start: "+locationForms),
			required("to", "where you are going"),
			argument("arrive_by", "when you need to be there"),
			argument("depart_at", "the earliest you can leave"),
			argument("step_free", "yes if you need a step-free route"),
		},
		message: func(args map[string]string) (string, error) {
			var text strings.Builder
			fmt.Fprintf(&text, "Use plan_journey to plan a journey from %s to %s", args["from"], args["to"])
			if at := args["depart_at"]; at != "" {
				fmt.Fprintf(&text, ", leaving at %s", at)
			}
			if at := args["arrive_by"]; at != "" {
				fmt.Fprintf(&text, ", arriving by %s", at)
			}
			text.WriteString(".")
			switch strings.ToLower(args["step_free"]) {
			case "yes", "true":
				text.WriteString(" I need a step-free route.")
			case "", "no", "false":
			default:
				return "", fmt.Errorf("step_free %q: give yes or no", args["step_free"])
			}
			text.WriteString(" Compare the options and tell me about any problems on each leg.")
			return text.String(), nil
		},
	},
	{
		name: "next_departures", title: "Next departures",
		description: "Live departures from a station or stop.",
		arguments: []*mcp.PromptArgument{
			required("station", "station or stop name"),
			argument("towards", "only services heading this way"),
		},
		message: func(args map[string]string) (string, error) {
			text := fmt.Sprintf("Use find_places to get the id for %s, then get_departures. What leaves there next", args["station"])
			if towards := args["towards"]; towards != "" {
				text += " towards " + towards
			}
			return text + ", and in how many minutes?", nil
		},
	},
	{
		name: "line_status", title: "Line status",
		description: "How a line, or every line, is running.",
		arguments:   []*mcp.PromptArgument{argument("line", "line name or bus number; leave empty for all lines")},
		message: func(args map[string]string) (string, error) {
			if line := args["line"]; line != "" {
				return fmt.Sprintf("Use get_line_status for this line: %s. Is it running normally, and if not, where?", line), nil
			}
			return "Use get_line_status for all lines and network notices. What is not running normally?", nil
		},
	},
	{
		name: "station_access", title: "Step-free station check",
		description: "Step-free access and lift faults at a station now.",
		arguments:   []*mcp.PromptArgument{required("station", "station name")},
		message: func(args map[string]string) (string, error) {
			return fmt.Sprintf("Use find_places to get the id for %s, then get_station_access. "+
				"Can I get from the street to the train without steps right now?", args["station"]), nil
		},
	},
	{
		name: "recheck_route", title: "Re-check my route",
		description: "Check a planned route again before leaving.",
		arguments:   []*mcp.PromptArgument{argument("route_token", "the token of a planned option; leave empty for the one planned in this chat")},
		message: func(args map[string]string) (string, error) {
			route := "the route you planned for me"
			if token := args["route_token"]; token != "" {
				route = "the route with route_token " + token
			}
			return fmt.Sprintf("I'm about to leave. Use check_route to re-check %s. Does it still work? "+
				"If you can't tell which route I mean, ask me.", route), nil
		},
	},
}

// addPrompts registers the prompts on server.
func addPrompts(server *mcp.Server) {
	for _, p := range prompts {
		server.AddPrompt(
			&mcp.Prompt{Name: p.name, Title: p.title, Description: p.description, Arguments: p.arguments},
			func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				return p.get(req.Params.Arguments)
			})
	}
}

// get fills the prompt. The SDK refuses a missing required argument; a blank
// one is refused here the same way.
func (p prompt) get(given map[string]string) (*mcp.GetPromptResult, error) {
	args := map[string]string{}
	for _, a := range p.arguments {
		args[a.Name] = strings.TrimSpace(given[a.Name])
		if a.Required && args[a.Name] == "" {
			return nil, invalidParams(fmt.Sprintf("missing required argument %q", a.Name))
		}
	}
	text, err := p.message(args)
	if err != nil {
		return nil, invalidParams(err.Error())
	}
	return &mcp.GetPromptResult{
		Description: p.description,
		Messages:    []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}},
	}, nil
}

func invalidParams(message string) error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: message}
}
