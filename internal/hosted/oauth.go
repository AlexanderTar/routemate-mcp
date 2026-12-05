package hosted

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// CodeLifetime bounds how long an authorization code stays usable.
const CodeLifetime = time.Minute

// Server wires the hosted OAuth endpoints over a Store. userOf resolves
// the signed-in user for a request; the sign-in package provides the
// session-backed resolver, tests use a fixed one. BaseURL is the configured
// public origin (https://routemate.city in production); iss and metadata
// links derive from it and never from the request Host.
type Server struct {
	store   *Store
	userOf  func(*http.Request) (string, bool)
	now     func() time.Time
	BaseURL string
	// mailDomain is the contact mail domain; see Options.
	mailDomain string
	// name and pricing are what the pages say; see Options.
	name    string
	pricing Pricing

	firebaseProject string
	firebaseKeys    map[string]*rsa.PublicKey

	emailSender EmailSender

	billingHook BillingHook
	// billing is nil without Stripe settings: nothing is sold or gated.
	billing *billing
	// idp is nil when neither Google nor Apple sign-in is set up.
	idp *idpSignIn

	budgets budgets

	// readyUpstream checks the journey backend for readiness; nil skips
	// it. It must not spend any caller budget: production passes a direct
	// reachability probe, and tests pass a fake.
	readyUpstream func(ctx context.Context) error

	// upstreamMu guards the cached readiness probe result. /readyz is
	// public, so every hit must not become a live backend call against
	// the shared key's quota: the last result is reused for
	// upstreamCacheTTL.
	upstreamMu  sync.Mutex
	upstreamErr error
	upstreamAt  time.Time

	// emailMu guards emailIPHists, the per-client send times behind the
	// sign-in mail cap. The per-address and global caps read the
	// email_links rows instead, so they survive restarts.
	emailMu      sync.Mutex
	emailIPHists map[string][]time.Time

	cimd cimdState

	muxOnce sync.Once
	mux     *http.ServeMux
}

// issuer returns the configured public origin.
func (s *Server) issuer() string {
	if s.BaseURL != "" {
		return strings.TrimSuffix(s.BaseURL, "/")
	}
	return defaultBaseURL
}

func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// ServeHTTP serves the hosted endpoints. No response may be framed (every
// form here changes state) or cached (they carry tokens), and referrers stay
// on this site (sign-in link URLs carry a token).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.muxOnce.Do(s.buildMux)
	h := w.Header()
	h.Set("Content-Security-Policy", "frame-ancestors 'none'; script-src 'self'")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "same-origin")
	if s.unknownPath(r) {
		s.serveNotFound(w, r)
		return
	}
	s.mux.ServeHTTP(w, r)
}

// MountMCP mounts handler as /mcp behind the bearer guard beside the
// hosted pages server, the way serve --hosted listens. Unknown paths still
// get the not-found page, and /mcp and the discovery routes are never
// swallowed by it. A browser that opens /mcp goes to the home page instead.
// The command and the tests share this wiring so they cannot drift apart.
func (s *Server) MountMCP(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", redirectBrowsers(http.NewCrossOriginProtection().Handler(s.RequireAuth(next))))
	mux.Handle("/", s)
	return mux
}

// redirectBrowsers sends a plain browser navigation to the home page. It
// asks for HTML, not an event stream, and carries no credentials; everything
// else is an MCP client's and goes on to next, whose 401 starts sign-in.
func redirectBrowsers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept := strings.ToLower(strings.Join(r.Header.Values("Accept"), ","))
		if r.Method == http.MethodGet && len(r.Header.Values("Authorization")) == 0 &&
			strings.Contains(accept, "text/html") && !strings.Contains(accept, "text/event-stream") {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// unknownPath reports that no route has the request's path, so the site's own
// page can say so. A catch-all route would do that too, but would also hide
// the mux's 405 for a known path asked with the wrong method.
func (s *Server) unknownPath(r *http.Request) bool {
	handler, pattern := s.mux.Handler(r)
	if pattern != "" {
		return false
	}
	var answer statusOnly
	handler.ServeHTTP(&answer, r)
	return answer.status == http.StatusNotFound
}

// statusOnly takes a response and keeps only its status.
type statusOnly struct{ status int }

func (*statusOnly) Header() http.Header         { return http.Header{} }
func (*statusOnly) Write(b []byte) (int, error) { return len(b), nil }
func (a *statusOnly) WriteHeader(status int)    { a.status = status }

func (s *Server) buildMux() {
	s.mux = http.NewServeMux()
	for pattern, handler := range map[string]http.HandlerFunc{
		"GET /healthz":               s.serveHealthz,
		"GET /readyz":                s.serveReadyz,
		"GET /{$}":                   s.serveHome,
		"GET /privacy":               s.serveLegal("privacy", publicPages[1]),
		"GET /terms":                 s.serveLegal("terms", publicPages[2]),
		"GET /robots.txt":            s.serveRobots,
		"GET /sitemap.xml":           s.serveSitemap,
		"GET /llms.txt":              s.serveLLMs,
		"GET /site.webmanifest":      s.serveManifest,
		"GET /static/":               s.serveStatic,
		"GET /favicon.ico":           s.serveRootIcon,
		"GET /favicon.svg":           s.serveRootIcon,
		"GET /apple-touch-icon.png":  s.serveRootIcon,
		"GET /account/delete":        s.serveAccountDeletePage,
		"GET /account/deleted":       s.serveAccountDeleted,
		"POST /account/signout":      s.serveSignOut,
		"GET /authorize":             s.serveAuthorize,
		"POST /authorize":            s.serveAuthorizeDecision,
		"GET /signin":                s.serveSignIn,
		"POST /signin/token":         s.serveSignInToken,
		"POST /signin/email":         s.serveSignInEmail,
		"GET /signin/sent":           s.serveEmailSent,
		"GET /signin/email/complete": s.serveEmailComplete,
		"POST /signin/email/finish":  s.serveEmailFinish,
		"GET /apps":                  s.serveApps,
		"GET /account":               s.serveApps,
		"POST /apps/revoke":          s.serveAppsRevoke,
		"POST /account/delete":       s.serveAccountDelete,
		"POST /account/keys":         s.serveKeyCreate,
		"POST /account/keys/revoke":  s.serveKeyRevoke,
		"POST /token":                s.serveToken,
		"POST /revoke":               s.serveRevoke,
		"POST /register":             s.serveRegister,
	} {
		s.mux.HandleFunc(pattern, handler)
	}
	if s.idp != nil {
		s.routeIDP()
	}
	if s.billing != nil {
		s.mux.HandleFunc("POST /billing/checkout", s.serveCheckout)
		s.mux.HandleFunc("POST /billing/portal", s.servePortal)
		s.mux.HandleFunc("GET /billing/return", s.serveBillingReturn)
		s.mux.HandleFunc("GET /billing/cancelled", s.serveBillingCancelled)
		s.mux.HandleFunc("POST /billing/webhook", s.serveWebhook)
	}
	s.addDiscoveryRoutes(s.mux)
}

// resourceMetadataURL advertises the protected-resource metadata for the
// configured issuer.
func (s *Server) resourceMetadataURL() string {
	return s.issuer() + "/.well-known/oauth-protected-resource"
}

// hashSecret stores only the SHA-256 of a presented secret.
func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return fmt.Sprintf("%x", sum[:])
}

// randomSecret mints a prefixed opaque secret.
func randomSecret(prefix string) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("hosted: random: %w", err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Authorize validates an authorization request and issues a single-use
// code. PKCE is S256 only: an absent or weaker method is rejected so a
// client cannot downgrade the challenge. The redirect URI must match a
// registered value exactly; prefix and query tricks fail the match.
func (s *Server) Authorize(ctx context.Context, clientID, redirectURI, challenge, method, userID string) (string, error) {
	if userID == "" {
		return "", fmt.Errorf("hosted: authorize: sign-in required")
	}
	if method != "S256" {
		return "", fmt.Errorf("hosted: authorize: code_challenge_method must be S256")
	}
	if !validChallenge(challenge) {
		return "", fmt.Errorf("hosted: authorize: code_challenge required")
	}
	client, err := s.lookupClient(ctx, clientID)
	if err != nil {
		return "", fmt.Errorf("hosted: authorize: unregistered client")
	}
	if !redirectAllowed(client.RedirectURIs, redirectURI) {
		return "", fmt.Errorf("hosted: authorize: redirect mismatch")
	}
	code, err := randomSecret("rm_code_")
	if err != nil {
		return "", err
	}
	now := s.clock().UTC()
	if _, err := s.store.CreateGrant(ctx, Grant{
		CodeHash:      hashSecret(code),
		ClientID:      clientID,
		UserID:        userID,
		RedirectURI:   redirectURI,
		CodeChallenge: challenge,
		ExpiresAt:     now.Add(CodeLifetime),
		CreatedAt:     now,
	}); err != nil {
		return "", fmt.Errorf("hosted: authorize: %w", err)
	}
	return code, nil
}

// loopbackRedirect splits the port off a plain-http redirect to this machine.
var loopbackRedirect = regexp.MustCompile(`^(http://(?:127\.0\.0\.1|\[::1\]|localhost))(?::\d{1,5})?([/?].*)?$`)

// redirectAllowed matches a redirect URI against the registered ones. The
// match is exact, except that a loopback redirect may use any port, which a
// native app only learns when it starts listening (RFC 8252 7.3).
func redirectAllowed(registered []string, uri string) bool {
	portless := func(u string) string { return loopbackRedirect.ReplaceAllString(u, "$1$2") }
	return !strings.Contains(uri, "#") &&
		slices.ContainsFunc(registered, func(r string) bool { return portless(r) == portless(uri) })
}

// validChallenge enforces the RFC 7636 shape: 43-128 unreserved characters.
func validChallenge(challenge string) bool {
	if len(challenge) < 43 || len(challenge) > 128 {
		return false
	}
	for i := 0; i < len(challenge); i++ {
		c := challenge[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			continue
		}
		return false
	}
	return true
}

// consentParams are the authorization request fields the consent decision
// posts back.
var consentParams = []string{"client_id", "redirect_uri", "code_challenge", "code_challenge_method", "state"}

func (s *Server) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.currentUser(r)
	if !ok {
		next := url.QueryEscape(r.URL.RequestURI())
		http.Redirect(w, r, "/signin?next="+next, http.StatusFound)
		return
	}
	q := r.URL.Query()
	if q.Get("response_type") != "code" {
		s.writeBadAuthorize(w)
		return
	}
	client, redirectURI, _, _, err := s.checkAuthorizeRequest(r.Context(), q)
	if err != nil {
		s.writeBadAuthorize(w)
		return
	}
	target, err := url.Parse(redirectURI)
	if err != nil {
		s.writeBadAuthorize(w)
		return
	}
	user, err := s.store.GetUser(r.Context(), userID)
	if err != nil {
		s.writeBadAuthorize(w)
		return
	}
	csrf, err := s.consentCSRF(w, r)
	if err != nil {
		s.writeBadAuthorize(w)
		return
	}
	redirectHost := cmp.Or(target.Host, redirectURI)
	body := consentPage{
		RedirectHost: redirectHost,
		Email:        user.Email,
		CSRF:         csrf,
		Pending:      r.URL.RequestURI(),
		SwitchURL:    "/signin?next=" + url.QueryEscape(r.URL.RequestURI()),
	}
	body.Client, body.Initial, body.Unverified = appHost(client.ID, redirectHost)
	for _, name := range consentParams {
		body.Params = append(body.Params, formParam{name, q.Get(name)})
	}
	name, title := "consent", "Allow "+body.Client
	// A user with no plan is asked to choose one first. Allowing is not
	// refused without one: the tools themselves are what a plan buys.
	if s.billing != nil {
		plan, err := s.planOf(r.Context(), userID)
		if err != nil {
			s.billingFailed(w, userID, err)
			return
		}
		if plan.State == planNew {
			name, title = "needs_plan", "Choose a plan"
		}
	}
	s.writePage(w, http.StatusOK, name, page{Title: title, Nav: "account", Body: body})
}

// consentPage is the data of the consent and plan-needed pages. Client is the
// host we name the app by; the name it gives itself is never shown. Params
// are the authorization request fields the decision posts back.
type consentPage struct {
	Client, Initial string
	Unverified      bool
	RedirectHost    string
	Email           string
	Params          []formParam
	CSRF            string
	// Pending is this request, to come back to after paying.
	Pending   string
	SwitchURL string
}

// formParam is one hidden form field.
type formParam struct{ Name, Value string }

// checkAuthorizeRequest validates an authorization request's client,
// redirect, challenge and method without minting anything.
func (s *Server) checkAuthorizeRequest(ctx context.Context, q url.Values) (client Client, redirectURI, challenge, method string, err error) {
	method = q.Get("code_challenge_method")
	challenge = q.Get("code_challenge")
	redirectURI = q.Get("redirect_uri")
	if method != "S256" || !validChallenge(challenge) {
		return Client{}, "", "", "", fmt.Errorf("hosted: authorize: bad challenge")
	}
	client, err = s.lookupClient(ctx, q.Get("client_id"))
	if err != nil {
		return Client{}, "", "", "", fmt.Errorf("hosted: authorize: unregistered client")
	}
	if !redirectAllowed(client.RedirectURIs, redirectURI) {
		return Client{}, "", "", "", fmt.Errorf("hosted: authorize: redirect mismatch")
	}
	return client, redirectURI, challenge, method, nil
}

// consentCSRF returns the CSRF token for the consent page's forms, first
// establishing a session for a hook-signed-in caller that has none.
func (s *Server) consentCSRF(w http.ResponseWriter, r *http.Request) (string, error) {
	if _, ok := s.sessionOf(r); ok {
		return sessionCSRF(r), nil
	}
	userID, ok := s.currentUser(r)
	if !ok {
		return "", fmt.Errorf("hosted: consent: sign-in required")
	}
	id, csrf, err := s.mintSession(r.Context(), userID)
	if err != nil {
		return "", err
	}
	setSessionCookie(w, id, s.clock().UTC().Add(SessionLifetime))
	return csrf, nil
}

// serveAuthorizeDecision handles the consent approval or denial. The
// session cookie and its CSRF token are required; a denial redirects back
// to the client with access_denied.
func (s *Server) serveAuthorizeDecision(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	sess, ok := s.sessionOf(r)
	if !ok {
		// Sign in, then come back to the same consent page.
		again := url.Values{"response_type": {"code"}}
		for _, name := range consentParams {
			again.Set(name, r.PostForm.Get(name))
		}
		next := url.QueryEscape("/authorize?" + again.Encode())
		http.Redirect(w, r, "/signin?next="+next, http.StatusFound)
		return
	}
	if !validCSRF(sess, r.Form.Get("csrf_token")) {
		http.Error(w, "bad csrf token", http.StatusForbidden)
		return
	}
	q := r.Form
	if _, redirectURI, _, _, err := s.checkAuthorizeRequest(r.Context(), url.Values{
		"client_id":             {q.Get("client_id")},
		"redirect_uri":          {q.Get("redirect_uri")},
		"code_challenge":        {q.Get("code_challenge")},
		"code_challenge_method": {q.Get("code_challenge_method")},
	}); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	} else if q.Get("decision") != "allow" {
		denyToClient(w, r, redirectURI, q.Get("state"), s.issuer())
		return
	} else {
		code, err := s.Authorize(r.Context(), q.Get("client_id"), redirectURI,
			q.Get("code_challenge"), q.Get("code_challenge_method"), sess.UserID)
		if err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		target, err := url.Parse(redirectURI)
		if err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		params := target.Query()
		params.Set("code", code)
		params.Set("iss", s.issuer())
		if state := q.Get("state"); state != "" {
			params.Set("state", state)
		}
		target.RawQuery = params.Encode()
		http.Redirect(w, r, target.String(), http.StatusFound)
	}
}

// denyToClient redirects back to the client with access_denied.
func denyToClient(w http.ResponseWriter, r *http.Request, redirectURI, state, issuer string) {
	target, err := url.Parse(redirectURI)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	params := target.Query()
	params.Set("error", "access_denied")
	params.Set("iss", issuer)
	if state != "" {
		params.Set("state", state)
	}
	target.RawQuery = params.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}
