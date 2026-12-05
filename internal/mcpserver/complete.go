package mcpserver

import (
	"context"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxCompletions is how many values one completion offers.
const maxCompletions = 10

// complete suggests values for a prompt argument while it is typed. Names
// come from the station data, which is read at most daily, so typing costs
// no place lookups. What was typed is not logged.
func (t *tools) complete(ctx context.Context, req *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
	var values []string
	if req.Params.Ref != nil && req.Params.Ref.Type == "ref/prompt" {
		values = t.argumentValues(ctx, req.Params.Ref.Name, req.Params.Argument.Name)
	}
	found := matching(values, req.Params.Argument.Value)
	total := len(found)
	return &mcp.CompleteResult{Completion: mcp.CompletionResultDetails{
		Values: found[:min(total, maxCompletions)], Total: total, HasMore: total > maxCompletions,
	}}, nil
}

// argumentValues lists everything a prompt argument can be completed to.
// Without station data there is nothing to offer, which is not an error:
// the argument can still be typed.
func (t *tools) argumentValues(ctx context.Context, name, argument string) []string {
	at := slices.IndexFunc(prompts, func(p prompt) bool { return p.name == name })
	if at < 0 || !slices.ContainsFunc(prompts[at].arguments, func(a *mcp.PromptArgument) bool { return a.Name == argument }) {
		return nil
	}
	switch argument {
	case "step_free":
		return []string{"yes", "no"}
	case "from", "to", "station", "towards", "line":
		data, err := t.stations.Load(ctx)
		if err != nil {
			return nil
		}
		if argument == "line" {
			return data.LineNames()
		}
		return data.StationNames()
	}
	return nil
}

// plain drops what people leave out when typing a name.
var plain = strings.NewReplacer("'", "", "’", "", ".", "")

// matching keeps the values holding typed: those starting with it first,
// then those with a word starting with it, then the rest, each group in the
// order given.
func matching(values []string, typed string) []string {
	want := plain.Replace(strings.ToLower(strings.TrimSpace(typed)))
	var ranked [3][]string
	for _, value := range values {
		name := plain.Replace(strings.ToLower(value))
		switch {
		case strings.HasPrefix(name, want):
			ranked[0] = append(ranked[0], value)
		case strings.Contains(name, " "+want) || strings.Contains(name, "-"+want):
			ranked[1] = append(ranked[1], value)
		case strings.Contains(name, want):
			ranked[2] = append(ranked[2], value)
		}
	}
	// Never nil: the protocol wants a list.
	return slices.Concat([]string{}, ranked[0], ranked[1], ranked[2])
}
