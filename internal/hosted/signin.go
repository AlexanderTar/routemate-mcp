package hosted

import (
	"cmp"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Cookies used before a session exists. The __Host- prefix stops a sibling
// subdomain from planting them.
const (
	// signInCookieName pairs with the sign-in forms' CSRF field.
	signInCookieName = "__Host-rm_signin"
	// emailCookieName remembers which address this browser asked a link for,
	// and where to go afterwards.
	emailCookieName = "__Host-rm_email_link"
)

// safeNext keeps a post-sign-in redirect on this site: a rooted path only,
// with nothing a browser could read as another host.
func safeNext(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" ||
		!strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, `\`) {
		return "/apps"
	}
	return next
}

func setHostCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

// signInCSRF returns this browser's CSRF token for the sign-in forms,
// setting its cookie on first use.
func signInCSRF(w http.ResponseWriter, r *http.Request) (string, error) {
	if c, err := r.Cookie(signInCookieName); err == nil && c.Value != "" {
		return c.Value, nil
	}
	token, err := randomSecret("rm_csrf_")
	if err != nil {
		return "", err
	}
	setHostCookie(w, signInCookieName, token, 0)
	return token, nil
}

// validSignInCSRF reports whether a sign-in form post carries this browser's
// token, so another site cannot sign a visitor into its own account.
func validSignInCSRF(r *http.Request) bool {
	c, err := r.Cookie(signInCookieName)
	return err == nil && c.Value != "" &&
		subtle.ConstantTimeCompare([]byte(c.Value), []byte(r.PostFormValue("csrf_token"))) == 1
}

// savedEmailRequest reads what this browser asked a sign-in link for.
func savedEmailRequest(r *http.Request) url.Values {
	c, err := r.Cookie(emailCookieName)
	if err != nil {
		return url.Values{}
	}
	values, err := url.ParseQuery(c.Value)
	if err != nil {
		return url.Values{}
	}
	return values
}

func (s *Server) writeSignInFailed(w http.ResponseWriter, status int) {
	s.writeResult(w, status, "signin", result{
		Tone: "danger", Icon: "alert", Title: "Sign-in failed",
		Lede: "We couldn't sign you in. Please try again.", Actions: []action{toSignIn, toHome},
	})
}

func (s *Server) writeSignUpClosed(w http.ResponseWriter) {
	s.writeResult(w, http.StatusForbidden, "signin", result{
		Tone: "neutral", Icon: "lock", Title: "Sign-ups are closed",
		Lede:    "We aren't taking new accounts at the moment. If you already have one, sign in with the same email address.",
		Actions: []action{toSignIn, toHome},
	})
}

// writeBadLink offers a new link, filled in for whoever asked for the old one.
func (s *Server) writeBadLink(w http.ResponseWriter, r *http.Request) {
	saved := savedEmailRequest(r)
	s.renderSignIn(w, r, http.StatusBadRequest, saved.Get("next"), signInPage{
		Email: saved.Get("email"),
		Alert: &notice{"That sign-in link has expired or was already used.", "Links work once, for a limited time. Send yourself a new one."},
	})
}

// signInPage is the data of the sign-in page.
type signInPage struct {
	Next, CSRF string
	// Client names the app waiting to be connected, if one is.
	Client, Initial   string
	Email, EmailError string
	Alert             *notice
	AppleURL          string
	GoogleURL         string
	// HasApple and HasGoogle say which redirect providers are set up.
	// A provider with any setting missing is off, and its button is hidden.
	HasApple  bool
	HasGoogle bool
}

// notice is what an alert says.
type notice struct{ Title, Text string }

// renderSignIn serves the sign-in page. The Apple and Google routes belong
// to the redirect sign-in flow; next goes with them. A provider that is off
// stays hidden: its button is not rendered.
func (s *Server) renderSignIn(w http.ResponseWriter, r *http.Request, status int, next string, body signInPage) {
	csrf, err := signInCSRF(w, r)
	if err != nil {
		s.writeSignInFailed(w, http.StatusInternalServerError)
		return
	}
	body.CSRF, body.Next = csrf, safeNext(next)
	query := "?next=" + url.QueryEscape(body.Next)
	body.AppleURL, body.GoogleURL = "/signin/apple"+query, "/signin/google"+query
	body.HasApple, body.HasGoogle = s.hasProvider("apple"), s.hasProvider("google")
	title := "Sign in"
	if client, ok := s.pendingClient(r, body.Next); ok {
		body.Client, body.Initial, _ = appHost(client.ID, hostOf(client.RedirectURIs))
		title = "Sign in to connect " + body.Client
	}
	if body.EmailError != "" {
		title = "Error: " + title
	}
	s.writePage(w, status, "signin", page{Title: title, Body: body})
}

func (s *Server) serveSignIn(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	next := q.Get("next")
	// A plan chosen on the home page is carried to the account page.
	if plan := q.Get("plan"); next == "" && priceLookupKeys[plan] != "" {
		next = "/account?plan=" + plan
	}
	s.renderSignIn(w, r, http.StatusOK, next, signInPage{})
}

// finishSignIn starts the session and sends the browser on.
func (s *Server) finishSignIn(w http.ResponseWriter, r *http.Request, userID, next string) {
	if err := s.StartSession(w, r, userID); err != nil {
		s.writeSignInFailed(w, http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, safeNext(next), http.StatusSeeOther)
}

// serveSignInToken accepts a Firebase ID token from Sign in with Apple or
// Google.
func (s *Server) serveSignInToken(w http.ResponseWriter, r *http.Request) {
	if !validSignInCSRF(r) {
		http.Error(w, "bad csrf token", http.StatusForbidden)
		return
	}
	uid, email, verified, err := s.VerifyIDToken(r.Context(), r.PostFormValue("id_token"))
	if err != nil {
		s.writeSignInFailed(w, http.StatusUnauthorized)
		return
	}
	user, err := s.UpsertUserFromFirebase(r.Context(), uid, email, verified)
	if errors.Is(err, ErrSignUpClosed) {
		s.writeSignUpClosed(w)
		return
	}
	if err != nil {
		s.writeSignInFailed(w, http.StatusUnauthorized)
		return
	}
	s.finishSignIn(w, r, user.ID, r.PostFormValue("next"))
}

// serveSignInEmail mails a sign-in link. The send answers with a redirect
// to a GET page, so reloading never re-sends. A refused send (over a rate
// cap, for example) redirects to the same page a send would, so the limit
// leaks nothing about addresses or caps.
func (s *Server) serveSignInEmail(w http.ResponseWriter, r *http.Request) {
	if !validSignInCSRF(r) {
		http.Error(w, "bad csrf token", http.StatusForbidden)
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.PostFormValue("email")))
	next := safeNext(r.PostFormValue("next"))
	ip := clientIP(r)
	sent := func() {
		// The cooldown lives in this browser's own cookie, stamped on
		// every POST alike, so the follow-up page never reads the store
		// and learns nothing about other addresses or limits.
		saved := url.Values{"email": {email}, "next": {next},
			"at": {strconv.FormatInt(s.clock().UTC().Unix(), 10)}}
		setHostCookie(w, emailCookieName, saved.Encode(), int(EmailLinkLifetime.Seconds()))
		http.Redirect(w, r, "/signin/sent?next="+url.QueryEscape(next)+"&sent=1", http.StatusSeeOther)
	}
	// A limit-check outage fails closed: the handler answers the neutral
	// page without sending, so the outage neither becomes unbounded sends
	// nor leaks anything about addresses or limits.
	if limited, err := s.emailSendLimited(r.Context(), email, ip); err != nil {
		slog.Error("email limit check failed", "error", err.Error())
		sent()
		return
	} else if limited {
		sent()
		return
	}
	if _, err := s.RequestEmailLink(r.Context(), email); err != nil {
		if errors.Is(err, errInvalidEmail) {
			s.renderSignIn(w, r, http.StatusBadRequest, next, signInPage{
				Email: r.PostFormValue("email"), EmailError: "Enter an email address like name@example.com.",
			})
			return
		}
		s.renderSignIn(w, r, http.StatusBadGateway, next, signInPage{
			Email: email, Alert: &notice{"We couldn't send the email.", "Please try again."},
		})
		return
	}
	s.noteEmailSend(ip)
	sent()
}

// serveEmailComplete shows the confirm button for a link. Opening a link
// changes nothing, so a mail scanner cannot use it up.
func (s *Server) serveEmailComplete(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	link, err := s.openEmailLink(r.Context(), token)
	if err != nil {
		s.writeBadLink(w, r)
		return
	}
	csrf, err := signInCSRF(w, r)
	if err != nil {
		s.writeSignInFailed(w, http.StatusInternalServerError)
		return
	}
	s.writeConfirm(w, http.StatusOK, confirmPage{
		Token:      token,
		CSRF:       csrf,
		NeedsEmail: !strings.EqualFold(savedEmailRequest(r).Get("email"), link.Email),
	})
}

// serveEmailFinish redeems a link. A browser that did not ask for it must
// name the address, so a link sent by someone else cannot silently sign a
// visitor into the sender's account.
func (s *Server) serveEmailFinish(w http.ResponseWriter, r *http.Request) {
	if !validSignInCSRF(r) {
		http.Error(w, "bad csrf token", http.StatusForbidden)
		return
	}
	token := r.PostFormValue("token")
	link, err := s.openEmailLink(r.Context(), token)
	if err != nil {
		s.writeBadLink(w, r)
		return
	}
	saved := savedEmailRequest(r)
	asked := strings.EqualFold(saved.Get("email"), link.Email)
	if !asked && !strings.EqualFold(strings.TrimSpace(r.PostFormValue("email")), link.Email) {
		s.writeConfirm(w, http.StatusBadRequest, confirmPage{
			Token:      token,
			CSRF:       r.PostFormValue("csrf_token"),
			NeedsEmail: true,
			Email:      r.PostFormValue("email"),
			Error:      "That isn't the address this link was sent to.",
		})
		return
	}
	user, err := s.CompleteEmailLink(r.Context(), token)
	if errors.Is(err, ErrSignUpClosed) {
		s.writeSignUpClosed(w)
		return
	}
	if err != nil {
		s.writeBadLink(w, r)
		return
	}
	next := ""
	if asked {
		next = saved.Get("next")
		setHostCookie(w, emailCookieName, "", -1)
	}
	s.finishSignIn(w, r, user.ID, next)
}

// serveEmailSent shows the check-your-email page after a send. A send and a
// refused send redirect here alike, so the page leaks nothing about limits.
// The resend control is disabled until this browser's own cooldown ends; a
// disabled page reloads itself by a meta refresh, with no JavaScript.
func (s *Server) serveEmailSent(w http.ResponseWriter, r *http.Request) {
	saved := savedEmailRequest(r)
	email := saved.Get("email")
	next := safeNext(cmp.Or(r.URL.Query().Get("next"), saved.Get("next")))
	if email == "" {
		http.Redirect(w, r, "/signin?next="+url.QueryEscape(next), http.StatusSeeOther)
		return
	}
	csrf, err := signInCSRF(w, r)
	if err != nil {
		s.writeSignInFailed(w, http.StatusInternalServerError)
		return
	}
	// The cooldown comes only from this browser's saved send time, stamped
	// on every POST alike. The store is never read here, so the page cannot
	// reveal whether an address was mailed or a cap was hit.
	now := s.clock().UTC()
	disabled := false
	remaining := time.Duration(0)
	if sec, err := strconv.ParseInt(saved.Get("at"), 10, 64); err == nil {
		if elapsed := now.Sub(time.Unix(sec, 0).UTC()); elapsed < emailResendCooldown {
			disabled, remaining = true, emailResendCooldown-elapsed
		}
	}
	body := sentPage{Email: email, Next: next, CSRF: csrf, Disabled: disabled}
	p := page{Title: "Check your email", Body: body}
	if disabled {
		p.Refresh = "/signin/sent?next=" + url.QueryEscape(next)
		p.RefreshSeconds = int((remaining + time.Second - 1) / time.Second)
	}
	s.writePage(w, http.StatusOK, "signin_sent", p)
}

// sentPage is the data of the check-your-email page. It can send again;
// the resend control stays disabled until the cooldown ends.
type sentPage struct {
	Email, Next, CSRF string
	Disabled          bool
}

// confirmPage is the data of the page that finishes an email sign-in.
type confirmPage struct {
	Token, CSRF  string
	NeedsEmail   bool
	Email, Error string
}

// hasProvider reports whether the named redirect provider is set up.
func (s *Server) hasProvider(name string) bool {
	if s.idp == nil {
		return false
	}
	for _, p := range s.idp.providers {
		if p.name == name {
			return true
		}
	}
	return false
}

func (s *Server) writeConfirm(w http.ResponseWriter, status int, body confirmPage) {
	title := "Finish signing in"
	if body.NeedsEmail {
		title = "Confirm your email"
	}
	if body.Error != "" {
		title = "Error: " + title
	}
	s.writePage(w, status, "signin_confirm", page{Title: title, Body: body})
}
