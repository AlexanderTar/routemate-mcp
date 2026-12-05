package hosted

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// e2eHarness is the whole hosted stack on real HTTP: the MountMCP wiring
// around the real MCP server, with a fake mail sender and a fake Stripe.
// Nothing leaves the machine: the upstream answers `{}`, and a point query
// resolves without it.
type e2eHarness struct {
	srv    *Server
	sender *fakeSender
	fake   *fakeStripe
	server *httptest.Server
	client *http.Client
	jar    map[string]*http.Cookie
}

func newE2EHarness(t *testing.T) *e2eHarness {
	t.Helper()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	fake := newFakeStripe(t)
	sender := &fakeSender{}
	srv := New(store, Options{
		BaseURL:     "https://routemate.city",
		EmailSender: sender,
		Stripe:      StripeConfig{SecretKey: "sk_test_fake", WebhookSecret: testWebhookSecret, apiURL: fake.url},
	})
	backend := roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	// The listener comes first so the issuer names the address under test.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv.BaseURL = "http://" + listener.Addr().String()
	server := httptest.NewUnstartedServer(hostedMountWithBackend(t, srv, backend))
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	// Redirects are answers the test asserts on: the client must not follow
	// them the way a browser would.
	noRedirect := server.Client()
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &e2eHarness{srv: srv, sender: sender, fake: fake, server: server,
		client: noRedirect, jar: map[string]*http.Cookie{}}
}

// do sends one request with the harness's cookies and keeps the answer's.
func (h *e2eHarness) do(t *testing.T, method, target, body, contentType string) (int, http.Header, string) {
	t.Helper()
	return h.doHeaders(t, method, target, body, contentType, nil)
}

// doHeaders sends one request with extra headers, keeping cookies.
func (h *e2eHarness) doHeaders(t *testing.T, method, target, body, contentType string, headers map[string]string) (int, http.Header, string) {
	t.Helper()
	reader := strings.NewReader(body)
	req, err := http.NewRequestWithContext(t.Context(), method, h.server.URL+target, reader)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	for _, c := range h.jar {
		req.AddCookie(c)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, target, err)
	}
	for _, c := range resp.Cookies() {
		if c.MaxAge < 0 {
			delete(h.jar, c.Name)
			continue
		}
		h.jar[c.Name] = c
	}
	return resp.StatusCode, resp.Header, string(raw)
}

func (h *e2eHarness) get(t *testing.T, target string) (int, http.Header, string) {
	t.Helper()
	return h.do(t, http.MethodGet, target, "", "")
}

func (h *e2eHarness) postForm(t *testing.T, target string, form url.Values) (int, http.Header, string) {
	t.Helper()
	return h.do(t, http.MethodPost, target, form.Encode(), "application/x-www-form-urlencoded")
}

// Unit 2: the whole hosted journey over real HTTP with real PKCE —
// email sign-in, client registration, consent, code exchange, the plan gate
// refusing a real tool call, POST /billing/checkout making the Stripe
// customer, a signed checkout.session.completed webhook unlocking the same
// call, and revocation ending in 401.
func TestHostedEndToEnd(t *testing.T) {
	h := newE2EHarness(t)

	// The discovery routes and the not-found page share the mux under test.
	if status, _, _ := h.get(t, "/.well-known/oauth-authorization-server"); status != http.StatusOK {
		t.Fatalf("discovery = %d, want 200", status)
	}
	if status, header, _ := h.get(t, "/no-such-page"); status != http.StatusNotFound ||
		!strings.Contains(header.Get("Content-Type"), "text/html") {
		t.Fatalf("unknown path = %d %q, want the 404 page", status, header.Get("Content-Type"))
	}

	// Register a client, the way a client without a metadata document would.
	regBody, _, regRaw := h.do(t, http.MethodPost, "/register",
		`{"client_name":"E2E Agent","redirect_uris":["http://127.0.0.1/cb"]}`, "application/json")
	var reg registration
	if regBody != http.StatusCreated {
		t.Fatalf("register = %d %s, want 201", regBody, regRaw)
	}
	if err := jsonv2.Unmarshal([]byte(regRaw), &reg); err != nil || reg.ClientID == "" {
		t.Fatalf("register = %s (%v), want a client id", regRaw, err)
	}
	redirect := "http://127.0.0.1/cb"
	target := "/authorize?client_id=" + reg.ClientID +
		"&redirect_uri=" + redirect +
		"&code_challenge=" + testChallenge +
		"&code_challenge_method=S256&response_type=code&state=xyz"

	// Sign in over email: request a link, open it, finish it, land on consent.
	signinStatus, _, signinPage := h.get(t, "/signin?next="+url.QueryEscape(pathEscapeQuery(target)))
	if signinStatus != http.StatusOK {
		t.Fatalf("sign-in page = %d, want 200", signinStatus)
	}
	emailForm := formFields(t, signinPage, "/signin/email")
	emailForm.Set("email", "e2e@example.com")
	emailStatus, emailHeader, _ := h.postForm(t, "/signin/email", emailForm)
	if emailStatus != http.StatusSeeOther {
		t.Fatalf("email request = %d, want 303 to the sent page", emailStatus)
	}
	sentStatus, _, sentPage := h.get(t, mustParse(t, emailHeader.Get("Location")).RequestURI())
	if sentStatus != http.StatusOK || !strings.Contains(sentPage, "e2e@example.com") {
		t.Fatalf("sent page = %d, want 200 naming the address", sentStatus)
	}
	if len(h.sender.link) != 1 {
		t.Fatalf("mailed %d links, want 1", len(h.sender.link))
	}
	link, err := url.Parse(h.sender.link[0])
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	confirmStatus, _, confirmPage := h.get(t, link.RequestURI())
	if confirmStatus != http.StatusOK {
		t.Fatalf("link open = %d, want the confirm page", confirmStatus)
	}
	finishForm := formFields(t, confirmPage, "/signin/email/finish")
	finishStatus, finishHeader, _ := h.postForm(t, "/signin/email/finish", finishForm)
	if finishStatus != http.StatusSeeOther {
		t.Fatalf("finish = %d, want 303", finishStatus)
	}
	consentStatus, _, consentPage := h.get(t, mustParse(t, finishHeader.Get("Location")).RequestURI())
	if consentStatus != http.StatusOK {
		t.Fatalf("consent = %d, want 200", consentStatus)
	}

	// Consent, then exchange the code with the real PKCE verifier.
	decision := formFields(t, consentPage, "/authorize")
	decision.Set("decision", "allow")
	allowStatus, allowHeader, _ := h.postForm(t, "/authorize", decision)
	if allowStatus != http.StatusFound {
		t.Fatalf("allow = %d, want 302", allowStatus)
	}
	back := mustParse(t, allowHeader.Get("Location"))
	if back.Query().Get("state") != "xyz" || back.Query().Get("code") == "" {
		t.Fatalf("redirected to %q, want the code with its state", allowHeader.Get("Location"))
	}
	tokenForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {back.Query().Get("code")},
		"redirect_uri":  {redirect},
		"client_id":     {reg.ClientID},
		"code_verifier": {testVerifier},
	}
	tokenStatus, _, tokenRaw := h.postForm(t, "/token", tokenForm)
	var pair tokenResponse
	if tokenStatus != http.StatusOK {
		t.Fatalf("exchange = %d %s, want 200", tokenStatus, tokenRaw)
	}
	if err := jsonv2.Unmarshal([]byte(tokenRaw), &pair); err != nil || pair.AccessToken == "" {
		t.Fatalf("exchange = %s (%v), want tokens", tokenRaw, err)
	}

	// The /mcp bearer guard wraps the real MCP server: list works without
	// a plan, but calling a tool is refused until the bills are paid.
	session, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "0"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: h.server.URL + "/mcp",
			HTTPClient: &http.Client{Transport: bearer(pair.AccessToken)}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	found := false
	for _, tool := range tools.Tools {
		if tool.Name == "find_places" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tools/list lacks find_places: %+v", tools.Tools)
	}
	callPlaces := func() (*mcp.CallToolResult, error) {
		return session.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "find_places", Arguments: map[string]any{"query": "51.5,-0.12"},
		})
	}
	refused, err := callPlaces()
	if err != nil {
		t.Fatalf("tools/call without a plan: %v", err)
	}
	if !refused.IsError || !strings.Contains(callText(refused), "/account") {
		t.Fatalf("call without a plan = error %v %q, want the account-page refusal",
			refused.IsError, callText(refused))
	}

	// Checkout creates the Stripe customer the webhook will unlock: the
	// account page's form carries this session's CSRF.
	accountStatus, _, accountPage := h.get(t, "/account")
	if accountStatus != http.StatusOK {
		t.Fatalf("account = %d, want 200", accountStatus)
	}
	checkoutForm := formFields(t, accountPage, "/billing/checkout")
	checkoutForm.Set("plan", "monthly")
	checkoutStatus, checkoutHeader, _ := h.postForm(t, "/billing/checkout", checkoutForm)
	if checkoutStatus != http.StatusSeeOther {
		t.Fatalf("checkout = %d, want 303", checkoutStatus)
	}
	if loc := checkoutHeader.Get("Location"); !strings.HasPrefix(loc, "https://checkout.stripe.example/") {
		t.Fatalf("checkout redirects to %q, want Stripe Checkout", loc)
	}

	// A signed checkout webhook arrives: the same call is allowed, with the
	// open data credit on the answer.
	user, err := h.srv.store.GetUserByEmail(t.Context(), "e2e@example.com")
	if err != nil {
		t.Fatalf("signed-in user: %v", err)
	}
	customer, err := h.srv.store.GetStripeCustomer(t.Context(), user.ID)
	if err != nil {
		t.Fatalf("stripe customer: %v", err)
	}
	const subscription = "sub_e2e_hosted_1"
	h.fake.setSubscription(subscription, customer, "active", "active")
	h.fake.setSession("cs_test_new", customer, user.ID, subscription)
	webhookBody := checkoutCompleted(t, "evt_e2e_hosted_checkout", "cs_test_new", customer, subscription, user.ID)
	webhookStatus, _, _ := h.doHeaders(t, http.MethodPost, "/billing/webhook", string(webhookBody),
		"application/json", map[string]string{"Stripe-Signature": sign(webhookBody, testWebhookSecret, time.Now())})
	if webhookStatus != http.StatusOK {
		t.Fatalf("webhook = %d, want 200", webhookStatus)
	}
	allowed, err := callPlaces()
	if err != nil {
		t.Fatalf("tools/call with a plan: %v", err)
	}
	if allowed.IsError {
		t.Fatalf("call with a plan refused: %q", callText(allowed))
	}
	answer, _ := allowed.StructuredContent.(map[string]any)
	places, _ := answer["places"].([]any)
	credit, _ := answer["attribution"].(string)
	if len(places) != 1 || credit == "" {
		t.Fatalf("call with a plan = %+v, want one place with attribution", answer)
	}

	// Revoke the token: the same bearer is now refused with 401.
	if status, _, _ := h.postForm(t, "/revoke", url.Values{"token": {pair.AccessToken}}); status != http.StatusOK {
		t.Fatalf("revoke = %d, want 200", status)
	}
	revokedReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+"/mcp", nil)
	if err != nil {
		t.Fatalf("revoke probe: %v", err)
	}
	revokedReq.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	revokedResp, err := h.client.Do(revokedReq)
	if err != nil {
		t.Fatalf("revoked call: %v", err)
	}
	_ = revokedResp.Body.Close()
	if revokedResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked bearer = %d, want 401", revokedResp.StatusCode)
	}
	if _, err := callPlaces(); err == nil {
		t.Fatal("tools/call with a revoked token succeeded")
	}
}

// checkoutCompleted is the recorded checkout.session.completed event pointed
// at the session and customer the harness's own POST /billing/checkout made,
// so the webhook exercises the checkout path a paying user takes.
func checkoutCompleted(t *testing.T, id, session, customer, subscription, userID string) []byte {
	t.Helper()
	body := fixture(t, "event_checkout_completed")
	body["id"] = id
	data, _ := body["data"].(map[string]any)
	object, _ := data["object"].(map[string]any)
	object["id"] = session
	object["customer"] = customer
	object["subscription"] = subscription
	object["client_reference_id"] = userID
	raw, err := jsonv2.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func callText(result *mcp.CallToolResult) string {
	var out strings.Builder
	for _, content := range result.Content {
		if c, ok := content.(*mcp.TextContent); ok {
			out.WriteString(c.Text)
		}
	}
	return out.String()
}
