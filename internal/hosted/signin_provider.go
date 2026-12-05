package hosted

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Sign in with Google and Apple as a server-side redirect flow. The browser
// leaves for the provider with a state and a hashed nonce, comes back with a
// code, and the server trades it for the provider's ID token, hands that to
// Firebase with the raw nonce, and signs in with the Firebase ID token.

// SignInConfig switches on Sign in with Google and Apple. A provider with
// any setting missing is off.
type SignInConfig struct {
	// FirebaseAPIKey is the Firebase web API key, a public identifier.
	FirebaseAPIKey string
	Google         GoogleConfig
	Apple          AppleConfig
	// client calls the providers; tests route it to fakes.
	client *http.Client
}

// GoogleConfig is the Google OAuth web client.
type GoogleConfig struct{ ClientID, ClientSecret string }

// AppleConfig is the Sign in with Apple Services ID and its signing key.
type AppleConfig struct {
	ServicesID, TeamID, KeyID string
	Key                       *ecdsa.PrivateKey
}

const (
	// providerSignInLifetime is how long a person has to finish at the
	// provider.
	providerSignInLifetime = 10 * time.Minute
	maxPendingSignIns      = 10_000
	// maxPendingNext bounds the one part of a pending sign-in the caller
	// sizes; a client's authorization request fits well inside it.
	maxPendingNext   = 8 << 10
	signInWithIdpURL = "https://identitytoolkit.googleapis.com/v1/accounts:signInWithIdp"
)

// errOtherMethod is Firebase saying the email's account uses another provider.
var errOtherMethod = errors.New("hosted: provider sign-in: account uses another method")

// providerClient never follows a redirect: the requests carry secrets.
var providerClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// idProvider is what differs between Google and Apple.
type idProvider struct {
	// name is the path segment, label what a person reads.
	name, label string
	// firebaseID is Identity Toolkit's providerId.
	firebaseID   string
	authorizeURL string
	tokenURL     string
	clientID     string
	clientSecret func(now time.Time) (string, error)
	scope        string
	pkce         bool
	// formPost providers answer with a cross-site POST, not a redirect.
	formPost bool
}

// idpSignIn holds the providers that are set up and the sign-ins under way.
type idpSignIn struct {
	firebaseAPIKey string
	client         *http.Client
	providers      []idProvider
	pending        pendingSignIns
}

// newIDPSignIn returns nil when neither provider is fully set up.
func newIDPSignIn(cfg SignInConfig) *idpSignIn {
	var providers []idProvider
	if g := cfg.Google; g.ClientID != "" && g.ClientSecret != "" {
		providers = append(providers, googleProvider(g))
	}
	if a := cfg.Apple; a.ServicesID != "" && a.TeamID != "" && a.KeyID != "" && a.Key != nil {
		providers = append(providers, appleProvider(a))
	}
	if cfg.FirebaseAPIKey == "" || len(providers) == 0 {
		return nil
	}
	return &idpSignIn{
		firebaseAPIKey: cfg.FirebaseAPIKey,
		client:         cmp.Or(cfg.client, providerClient),
		providers:      providers,
		pending:        pendingSignIns{limit: maxPendingSignIns},
	}
}

// routeIDP registers each set-up provider's start and callback.
func (s *Server) routeIDP() {
	for _, p := range s.idp.providers {
		s.mux.HandleFunc("GET /signin/"+p.name, s.serveProviderStart(p))
		method := http.MethodGet
		if p.formPost {
			method = http.MethodPost
		}
		s.mux.HandleFunc(method+" /signin/"+p.name+"/callback", s.serveProviderCallback(p))
	}
}

// pendingSignIn is what a callback must find again.
type pendingSignIn struct {
	binderHash string
	nonce      string
	verifier   string
	next       string
	expires    time.Time
}

// pendingSignIns holds the sign-ins waiting for their callback, by state.
// ponytail: in memory on the single replica, so a restart makes anyone
// mid sign-in start again; store them in the database for more replicas.
type pendingSignIns struct {
	mu      sync.Mutex
	limit   int
	byState map[string]pendingSignIn
}

// put adds a sign-in, dropping expired ones and then the oldest when full.
func (p *pendingSignIns) put(state string, v pendingSignIn, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byState == nil {
		p.byState = map[string]pendingSignIn{}
	}
	if len(p.byState) >= p.limit {
		maps.DeleteFunc(p.byState, func(_ string, old pendingSignIn) bool { return !now.Before(old.expires) })
	}
	if len(p.byState) >= p.limit {
		delete(p.byState, slices.MinFunc(slices.Collect(maps.Keys(p.byState)), func(a, b string) int {
			return p.byState[a].expires.Compare(p.byState[b].expires)
		}))
	}
	p.byState[state] = v
}

// take returns the sign-in for state once, and only to the browser that
// began it. Anyone else leaves it in place.
func (p *pendingSignIns) take(state, binder string, now time.Time) (pendingSignIn, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.byState[state]
	if !ok || subtle.ConstantTimeCompare([]byte(v.binderHash), []byte(hashSecret(binder))) != 1 {
		return pendingSignIn{}, false
	}
	delete(p.byState, state)
	return v, now.Before(v.expires)
}

// binderCookie ties a callback to the browser that began the sign-in. A
// cross-site POST only carries it with SameSite=None.
func (p idProvider) binderCookie(value string, maxAge int) *http.Cookie {
	sameSite := http.SameSiteLaxMode
	if p.formPost {
		sameSite = http.SameSiteNoneMode
	}
	return &http.Cookie{
		Name:     "__Host-rm_" + p.name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: sameSite,
		MaxAge:   maxAge,
	}
}

func (s *Server) redirectURI(p idProvider) string {
	return s.issuer() + "/signin/" + p.name + "/callback"
}

// serveProviderStart sends the browser to the provider.
func (s *Server) serveProviderStart(p idProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var secrets [4]string // state, nonce, binder, PKCE verifier
		for i := range secrets {
			secret, err := randomSecret("rm_idp_")
			if err != nil {
				s.writeSignInFailed(w, http.StatusInternalServerError)
				return
			}
			secrets[i] = secret
		}
		state, nonce, binder, verifier := secrets[0], secrets[1], secrets[2], secrets[3]
		next := r.URL.Query().Get("next")
		if len(next) > maxPendingNext {
			next = ""
		}
		now := s.clock()
		s.idp.pending.put(state, pendingSignIn{
			binderHash: hashSecret(binder),
			nonce:      nonce,
			verifier:   verifier,
			next:       safeNext(next),
			expires:    now.Add(providerSignInLifetime),
		}, now)
		query := url.Values{
			"response_type": {"code"},
			"client_id":     {p.clientID},
			"redirect_uri":  {s.redirectURI(p)},
			"scope":         {p.scope},
			"state":         {state},
			// The provider puts the hash in its ID token; Firebase gets the
			// raw nonce and checks the two match.
			"nonce": {hashedNonce(nonce)},
		}
		if p.pkce {
			sum := sha256.Sum256([]byte(verifier))
			query.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
			query.Set("code_challenge_method", "S256")
		}
		if p.formPost {
			query.Set("response_mode", "form_post")
		}
		http.SetCookie(w, p.binderCookie(binder, int(providerSignInLifetime.Seconds())))
		// Apple wants spaces as %20; a literal plus is already %2B.
		http.Redirect(w, r, p.authorizeURL+"?"+strings.ReplaceAll(query.Encode(), "+", "%20"), http.StatusFound)
	}
}

func hashedNonce(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return hex.EncodeToString(sum[:])
}

// maxCallbackForm bounds the form a provider posts.
const maxCallbackForm = 16 << 10

// callbackParams reads what the provider sent: only the body of a form post,
// only the query of a redirect.
func callbackParams(w http.ResponseWriter, r *http.Request, p idProvider) url.Values {
	if !p.formPost {
		return r.URL.Query()
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCallbackForm)
	if err := r.ParseForm(); err != nil {
		return url.Values{}
	}
	return r.PostForm
}

// serveProviderCallback finishes a sign-in the provider sent back.
func (s *Server) serveProviderCallback(p idProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		params := callbackParams(w, r, p)
		binder, err := r.Cookie(p.binderCookie("", 0).Name)
		var pending pendingSignIn
		ok := false
		if err == nil {
			pending, ok = s.idp.pending.take(params.Get("state"), binder.Value, s.clock())
		}
		if !ok {
			slog.Warn("provider sign-in refused", "provider", p.name, "reason", "unknown, expired or foreign state")
			s.renderSignIn(w, r, http.StatusBadRequest, "", signInPage{
				Alert: &notice{"That sign-in attempt expired or was already used.", "Please start again."},
			})
			return
		}
		http.SetCookie(w, p.binderCookie("", -1))
		if refusal := params.Get("error"); refusal != "" {
			slog.Info("provider sign-in cancelled", "provider", p.name, "code", errorName(refusal))
			s.renderSignIn(w, r, http.StatusBadRequest, pending.next, signInPage{
				Alert: &notice{"Sign-in with " + p.label + " was cancelled.", "Try again, or use an email link."},
			})
			return
		}
		user, err := s.providerUser(r.Context(), p, params.Get("code"), pending)
		if err != nil {
			slog.Warn("provider sign-in failed", "provider", p.name, "error", err.Error())
		}
		switch {
		case errors.Is(err, ErrSignUpClosed):
			s.writeSignUpClosed(w)
		case errors.Is(err, errOtherMethod):
			s.renderSignIn(w, r, http.StatusConflict, pending.next, signInPage{
				Alert: &notice{"An account with this email uses a different sign-in method.", "Use that one, or an email link."},
			})
		case err != nil:
			s.renderSignIn(w, r, http.StatusUnauthorized, pending.next, signInPage{
				Alert: &notice{"We couldn't sign you in with " + p.label + ".", "Try again, or use an email link."},
			})
		default:
			s.finishSignIn(w, r, user.ID, pending.next)
		}
	}
}

// providerUser trades the callback's code for the signed-in user.
func (s *Server) providerUser(ctx context.Context, p idProvider, code string, pending pendingSignIn) (User, error) {
	providerToken, err := s.exchangeCode(ctx, p, code, pending)
	if err != nil {
		return User{}, err
	}
	idToken, err := s.signInWithIdp(ctx, p, providerToken, pending.nonce)
	if err != nil {
		return User{}, err
	}
	uid, email, verified, err := s.VerifyIDToken(ctx, idToken)
	if err != nil {
		return User{}, err
	}
	return s.UpsertUserFromFirebase(ctx, uid, email, verified)
}

// exchangeCode returns the provider's ID token for code, checked to carry
// this sign-in's nonce. The token comes straight from the provider over TLS,
// and Firebase checks its signature.
func (s *Server) exchangeCode(ctx context.Context, p idProvider, code string, pending pendingSignIn) (string, error) {
	if code == "" {
		return "", fmt.Errorf("hosted: provider sign-in: no code")
	}
	secret, err := p.clientSecret(s.clock())
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {s.redirectURI(p)},
		"client_id":     {p.clientID},
		"client_secret": {secret},
	}
	if p.pkce {
		form.Set("code_verifier", pending.verifier)
	}
	var tokens struct {
		IDToken string `json:"id_token"`
	}
	if err := s.postProvider(ctx, "code exchange", p.tokenURL, "application/x-www-form-urlencoded", form.Encode(), &tokens); err != nil {
		return "", err
	}
	var claims struct {
		Nonce string `json:"nonce"`
	}
	parts := strings.Split(tokens.IDToken, ".")
	if len(parts) != 3 || decodeSegment(parts[1], &claims) != nil || claims.Nonce != hashedNonce(pending.nonce) {
		return "", fmt.Errorf("hosted: provider sign-in: id token does not carry this sign-in's nonce")
	}
	return tokens.IDToken, nil
}

// signInWithIdp gives Firebase the provider's ID token and returns the
// Firebase ID token.
func (s *Server) signInWithIdp(ctx context.Context, p idProvider, providerToken, nonce string) (string, error) {
	body, err := jsonv2.Marshal(map[string]any{
		"requestUri": s.redirectURI(p),
		"postBody": url.Values{
			"id_token":   {providerToken},
			"providerId": {p.firebaseID},
			"nonce":      {nonce},
		}.Encode(),
		"returnSecureToken": true,
	})
	if err != nil {
		return "", fmt.Errorf("hosted: provider sign-in: %w", err)
	}
	var reply struct {
		IDToken          string `json:"idToken"`
		NeedConfirmation bool   `json:"needConfirmation"`
	}
	if err := s.postProvider(ctx, "firebase sign-in", signInWithIdpURL, "application/json", string(body), &reply); err != nil {
		return "", err
	}
	if reply.NeedConfirmation {
		return "", errOtherMethod
	}
	return reply.IDToken, nil
}

// postProvider posts body and reads a JSON answer into out. The Firebase key
// goes in a header, so no URL in an error carries it.
func (s *Server) postProvider(ctx context.Context, step, target, contentType, body string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("hosted: provider sign-in: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	if target == signInWithIdpURL {
		req.Header.Set("X-Goog-Api-Key", s.idp.firebaseAPIKey)
	}
	resp, err := s.idp.client.Do(req)
	if err != nil {
		return fmt.Errorf("hosted: provider sign-in: %s: %w", step, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer := io.LimitReader(resp.Body, 1<<20)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hosted: provider sign-in: %s: status %d %s", step, resp.StatusCode, answerError(answer))
	}
	if err := jsonv2.UnmarshalRead(answer, out); err != nil {
		return fmt.Errorf("hosted: provider sign-in: %s: unreadable answer", step)
	}
	return nil
}

// answerError is the name of a provider's refusal: Google and Apple send
// {"error":name}, Identity Toolkit {"error":{"message":"NAME : detail"}}.
func answerError(body io.Reader) string {
	var reply struct {
		Error any `json:"error"`
	}
	if err := jsonv2.UnmarshalRead(body, &reply); err != nil {
		return errorName("")
	}
	if object, ok := reply.Error.(map[string]any); ok {
		reply.Error = object["message"]
	}
	text, _ := reply.Error.(string)
	return errorName(text)
}

// errorName keeps only a leading error name. A provider's description can
// quote what was sent, codes and secrets included, so it is never logged.
func errorName(text string) string {
	name, _, _ := strings.Cut(text, " ")
	if !errorNamePattern.MatchString(name) {
		return "unnamed"
	}
	return name
}

var errorNamePattern = regexp.MustCompile(`^[A-Za-z_]{1,64}$`)
