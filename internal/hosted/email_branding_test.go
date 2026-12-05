package hosted

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// captureRoundTrip records the Resend request body and answers 200.
type captureRoundTrip struct {
	body []byte
}

func (c *captureRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(req.Body)
	c.body = b
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(`{"id":"test"}`)),
	}, nil
}

func resendPayload(t *testing.T, sender *ResendSender) map[string]string {
	t.Helper()
	var payload struct {
		Subject string `json:"subject"`
		HTML    string `json:"html"`
		Text    string `json:"text"`
	}
	if err := json.Unmarshal(sender.Client.Transport.(*captureRoundTrip).body, &payload); err != nil {
		t.Fatalf("decode resend payload: %v", err)
	}
	return map[string]string{"subject": payload.Subject, "html": payload.HTML, "text": payload.Text}
}

// linkHrefs collects every a href in parsed HTML.
func linkHrefs(t *testing.T, body string) []string {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse html: %v", err)
	}
	var hrefs []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			for _, a := range n.Attr {
				if a.Key == "href" {
					hrefs = append(hrefs, a.Val)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return hrefs
}

// TestBrandedSignInEmail proves the transactional mail carries the link in
// both parts, escaped, with a subject naming the product.
func TestBrandedSignInEmail(t *testing.T) {
	link := "https://auth.example.com/signin/email/complete?token=abc123"
	cap := &captureRoundTrip{}
	sender := &ResendSender{
		APIKey: "test-key",
		From:   "test@example.com",
		Name:   "Waymark",
		Client: &http.Client{Transport: cap},
	}
	if err := sender.SendSignInLink(context.Background(), "user@example.com", link); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := resendPayload(t, sender)

	if got := payload["subject"]; !strings.Contains(got, "Waymark") {
		t.Fatalf("subject = %q, want it to name the configured product", got)
	}
	htmlBody := payload["html"]
	if htmlBody == "" {
		t.Fatal("html part is empty")
	}
	hrefs := linkHrefs(t, htmlBody)
	var matches int
	for _, h := range hrefs {
		if h == link {
			matches++
		}
	}
	if matches < 2 {
		t.Fatalf("only %d hrefs equal the sign-in link, want the button and the text link, got %q", matches, hrefs)
	}
	text := payload["text"]
	if text == "" {
		t.Fatal("text part is empty")
	}
	if !strings.Contains(text, link) {
		t.Fatalf("text part lacks the sign-in link")
	}
	for _, want := range []string{"Endurance Intelligence Ltd", "16803435"} {
		if !strings.Contains(htmlBody, want) {
			t.Errorf("html part lacks the company line %q", want)
		}
		if !strings.Contains(text, want) {
			t.Errorf("text part lacks the company line %q", want)
		}
	}
}

func TestBrandedSignInEmailEmbedsLogo(t *testing.T) {
	link := "https://auth.example.com/signin/email/complete?token=abc123"
	cap := &captureRoundTrip{}
	sender := &ResendSender{
		APIKey: "test-key",
		From:   "test@example.com",
		Client: &http.Client{Transport: cap},
	}
	if err := sender.SendSignInLink(context.Background(), "user@example.com", link); err != nil {
		t.Fatalf("send: %v", err)
	}
	var payload struct {
		HTML        string `json:"html"`
		Text        string `json:"text"`
		Attachments []struct {
			Filename    string `json:"filename"`
			Content     string `json:"content"`
			ContentID   string `json:"content_id"`
			ContentType string `json:"content_type"`
		} `json:"attachments"`
	}
	if err := json.Unmarshal(cap.body, &payload); err != nil {
		t.Fatalf("decode resend payload: %v", err)
	}
	if strings.Contains(payload.HTML, `src="http`) {
		t.Fatal("html references a remote image; the logo must be an inline attachment")
	}
	doc, err := html.Parse(strings.NewReader(payload.HTML))
	if err != nil {
		t.Fatalf("parse html: %v", err)
	}
	var cids []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "img" {
			for _, a := range n.Attr {
				if a.Key == "src" {
					cids = append(cids, a.Val)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if len(cids) == 0 {
		t.Fatal("html carries no image")
	}
	for _, src := range cids {
		id, ok := strings.CutPrefix(src, "cid:")
		if !ok || id == "" {
			t.Fatalf("image is not an inline attachment: %q", src)
		}
		var match bool
		for _, a := range payload.Attachments {
			if a.ContentID != id {
				continue
			}
			match = true
			raw, err := base64.StdEncoding.DecodeString(a.Content)
			if err != nil {
				t.Fatalf("attachment %q is not base64: %v", id, err)
			}
			if len(raw) < 8 || string(raw[:8]) != "\x89PNG\r\n\x1a\n" {
				t.Fatalf("attachment %q is not a PNG", id)
			}
		}
		if !match {
			t.Fatalf("no attachment carries content id %q", id)
		}
	}
}

func TestResendSenderFrom(t *testing.T) {
	for _, tc := range []struct {
		name             string
		from, senderName string
		want             string
	}{
		{"display name passes through",
			"RouteMate <signin@routemate.city>", "",
			"RouteMate <signin@routemate.city>"},
		{"bare address gains the product name",
			"signin@routemate.city", "",
			"RouteMate <signin@routemate.city>"},
		{"bare address gains the configured name",
			"mail@example.com", "Custom",
			"Custom <mail@example.com>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cap := &captureRoundTrip{}
			sender := &ResendSender{
				APIKey: "test-key",
				From:   tc.from,
				Name:   tc.senderName,
				Client: &http.Client{Transport: cap},
			}
			if err := sender.SendSignInLink(context.Background(), "user@example.com", "https://auth.example.com/x"); err != nil {
				t.Fatalf("send: %v", err)
			}
			var payload struct {
				From string `json:"from"`
			}
			if err := json.Unmarshal(cap.body, &payload); err != nil {
				t.Fatalf("decode resend payload: %v", err)
			}
			if payload.From != tc.want {
				t.Fatalf("from = %q, want %q", payload.From, tc.want)
			}
		})
	}
}

// TestNewWiresSenderFromOptions proves hosted.New carries the configured
// product name and base URL into the mail sender, so a configured name
// changes the pages and the mail together.
func TestNewWiresSenderFromOptions(t *testing.T) {
	srv, _, _ := newTestServer(t)
	sender := &ResendSender{APIKey: "test-key", From: "test@example.com"}
	_ = New(srv.store, Options{Name: "Waymark", BaseURL: "https://waymark.example", EmailSender: sender})
	if sender.Name != "Waymark" {
		t.Fatalf("sender name = %q, want %q", sender.Name, "Waymark")
	}
	if sender.BaseURL != "https://waymark.example" {
		t.Fatalf("sender base = %q, want %q", sender.BaseURL, "https://waymark.example")
	}
	subject, _, _, err := sender.buildSignInEmail("https://waymark.example/x")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !strings.Contains(subject, "Waymark") {
		t.Fatalf("subject %q lacks the configured name", subject)
	}
}

func TestBrandedSignInEmailEscapesLink(t *testing.T) {
	hostile := `https://auth.example.com/signin/email/complete?token="><script>alert(1)</script>`
	cap := &captureRoundTrip{}
	sender := &ResendSender{
		APIKey: "test-key",
		From:   "test@example.com",
		Client: &http.Client{Transport: cap},
	}
	if err := sender.SendSignInLink(context.Background(), "user@example.com", hostile); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := resendPayload(t, sender)
	htmlBody := payload["html"]
	if strings.Contains(htmlBody, "<script>") {
		t.Fatal("html contains the raw hostile link")
	}
	if strings.Contains(htmlBody, hostile) {
		t.Fatal("html contains the hostile link unescaped")
	}
	hrefs := linkHrefs(t, htmlBody)
	if len(hrefs) == 0 {
		t.Fatal("html carries no link href")
	}
	for _, h := range hrefs {
		if strings.ContainsAny(h, `"<>"`) {
			t.Fatalf("href carries raw markup: %q", h)
		}
	}
	if text := payload["text"]; !strings.Contains(text, hostile) {
		t.Fatal("text part lacks the sign-in link")
	}
}
