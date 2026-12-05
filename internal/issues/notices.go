package issues

import (
	"context"
	json "encoding/json/v2"
	"fmt"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Notice is one network-wide message, such as a strike, and the time it is
// about.
type Notice struct {
	Headline string
	Text     string
	URL      string
	Validity ref.Span
}

// FetchNotices returns the network-wide notices.
func FetchNotices(ctx context.Context, client *tfl.Client) ([]Notice, error) {
	resp, err := client.Get(ctx, "/status/yellowbannermessages")
	if err != nil {
		return nil, fmt.Errorf("issues: notices: %w", err)
	}
	var payload struct {
		Messages []struct {
			Headline   string `json:"headline"`
			SubContent string `json:"subContent"`
			URL        string `json:"url"`
			StartDate  string `json:"startDate"`
			EndDate    string `json:"endDate"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, fmt.Errorf("issues: notices: %w", err)
	}
	var out []Notice
	for _, message := range payload.Messages {
		span, err := ref.ParseSpan(message.StartDate, message.EndDate)
		if err != nil {
			continue
		}
		out = append(out, Notice{Headline: message.Headline, Text: message.SubContent, URL: message.URL, Validity: span})
	}
	return out, nil
}
