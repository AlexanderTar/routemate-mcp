package hosted

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// signInRoutes are served by the Apple and Google redirect flow, only where a
// provider is set up: the pages link to them either way.
var signInRoutes = []string{"/signin/apple", "/signin/google"}

// checkPage is what every hosted page must be, whatever it shows: one
// heading, labelled fields, references that resolve, no long dashes, and
// noindex unless it is public.
func checkPage(t *testing.T, srv *Server, rec *httptest.ResponseRecorder, public bool) dom {
	t.Helper()
	d := parseDOM(t, rec)
	if root := d.tags("html"); len(root) != 1 || attr(root[0], "lang") == "" {
		t.Error("the page has no language")
	}
	if titles := d.tags("title"); len(titles) != 1 || textOf(titles[0]) == "" {
		t.Error("the page has no title")
	}
	if got := len(d.tags("h1")); got != 1 {
		t.Errorf("h1 elements = %d, want 1", got)
	}
	if main := d.tags("main"); len(main) != 1 || attr(main[0], "id") != "main" || !slices.Contains(d.links(), "#main") {
		t.Error("no main landmark with a skip link to it")
	}
	if noindex := len(d.with("meta", "name", "robots")) == 1 && attr(d.with("meta", "name", "robots")[0], "content") == "noindex"; noindex == public {
		t.Errorf("noindex = %v on a page that is public = %v", noindex, public)
	}
	// An icon asked for by a name we have no drawing for renders as nothing.
	for _, icon := range d.with("svg", "class", "icon") {
		if icon.FirstChild == nil {
			t.Error("an icon has no drawing")
		}
	}
	checkReferences(t, d)
	checkNoLongDashes(t, d)
	checkResolves(t, srv, d)
	return d
}

// checkReferences proves ids are unique, what points at an id finds it, and
// every field and image is named.
func checkReferences(t *testing.T, d dom) {
	t.Helper()
	ids := map[string]int{}
	for _, n := range d.all(func(*html.Node) bool { return true }) {
		if id := attr(n, "id"); id != "" {
			ids[id]++
		}
	}
	for id, count := range ids {
		if count > 1 {
			t.Errorf("id %q is used %d times", id, count)
		}
	}
	for _, n := range d.all(func(*html.Node) bool { return true }) {
		for _, key := range []string{"aria-describedby", "aria-labelledby", "for", "data-copy"} {
			for _, id := range strings.Fields(attr(n, key)) {
				if ids[id] == 0 {
					t.Errorf("<%s %s=%q> points at nothing", n.Data, key, id)
				}
			}
		}
		if n.Data == "img" && !hasAttr(n, "alt") {
			t.Errorf("image %q has no alt", attr(n, "src"))
		}
		if n.Data != "input" || attr(n, "type") == "hidden" {
			continue
		}
		labelled := len(d.with("label", "for", attr(n, "id"))) > 0 && attr(n, "id") != ""
		for p := n.Parent; p != nil; p = p.Parent {
			labelled = labelled || p.Data == "label"
		}
		if !labelled {
			t.Errorf("input %q has no label", attr(n, "name"))
		}
	}
}

// checkNoLongDashes holds the owner's copy rule on everything a reader gets.
func checkNoLongDashes(t *testing.T, d dom) {
	t.Helper()
	texts := []string{textOf(d.root)}
	for _, n := range d.all(func(*html.Node) bool { return true }) {
		texts = append(texts, attr(n, "alt"), attr(n, "aria-label"), attr(n, "content"), attr(n, "placeholder"))
	}
	for _, text := range texts {
		if i := strings.IndexAny(text, "–—"); i >= 0 {
			t.Errorf("long dash in %q", text[max(0, i-60):min(len(text), i+60)])
		}
	}
}

// checkResolves proves every file and link on this site answers.
func checkResolves(t *testing.T, srv *Server, d dom) {
	t.Helper()
	var files, links []string
	for _, n := range d.tags("link") {
		if attr(n, "rel") != "canonical" {
			files = append(files, attr(n, "href"))
		}
	}
	for _, tag := range []string{"img", "script"} {
		for _, n := range d.tags(tag) {
			if src := attr(n, "src"); src != "" {
				files = append(files, src)
			}
		}
	}
	links = d.links()
	get := func(target string) int {
		target, _, _ = strings.Cut(target, "#")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, srv.issuer()+target, nil))
		return rec.Code
	}
	for _, file := range files {
		if !strings.HasPrefix(file, "/") {
			t.Errorf("file %q is not served from this site", file)
		} else if code := get(file); code != http.StatusOK {
			t.Errorf("file %q answers %d", file, code)
		}
	}
	for _, link := range links {
		path, _, _ := strings.Cut(link, "?")
		if !strings.HasPrefix(link, "/") || slices.Contains(signInRoutes, path) {
			continue
		}
		if code := get(link); code == http.StatusNotFound && path != "/billing/return" {
			t.Errorf("link %q is not found", link)
		}
	}
}

// pagesNow is the clock the page tests run at.
var pagesNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// site is a billing server at a fixed time with one signed-in user.
type site struct {
	payer
	fake *fakeStripe
	now  *time.Time
}

func newSite(t *testing.T) site {
	t.Helper()
	srv, fake := billingServer(t)
	now := new(pagesNow)
	srv.now = func() time.Time { return *now }
	srv.store.now = func() time.Time { return *now }
	return site{payer: newPayer(t, srv, "sam@example.com"), fake: fake, now: now}
}

// app registers a client and returns it with its authorization request.
// An https id is a client that published its metadata.
func (s site) app(t *testing.T, id, name, redirect string) (Client, string) {
	t.Helper()
	client := Client{ID: id, Name: name, RedirectURIs: []string{redirect}}
	if _, err := s.srv.store.db.ExecContext(t.Context(),
		`INSERT INTO oauth_clients (client_id, redirect_uris, created_at, name) VALUES (?, ?, ?, ?)`,
		id, `["`+redirect+`"]`, s.now.Format(time.RFC3339Nano), name); err != nil {
		t.Fatalf("register app: %v", err)
	}
	// Its document counts as just read, so nothing is fetched.
	if s.srv.cimd.fresh == nil {
		s.srv.cimd.fresh = map[string]time.Time{}
	}
	s.srv.cimd.fresh[id] = s.now.AddDate(1, 0, 0)
	return client, "/authorize?" + url.Values{
		"client_id":             {id},
		"redirect_uri":          {redirect},
		"code_challenge":        {testChallenge},
		"code_challenge_method": {"S256"},
		"response_type":         {"code"},
		"state":                 {"xyz"},
	}.Encode()
}

// connect gives the user's account a live token for a client.
func (s site) connect(t *testing.T, client Client) {
	t.Helper()
	code, err := s.srv.Authorize(t.Context(), client.ID, client.RedirectURIs[0], testChallenge, "S256", s.user.ID)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if _, err := s.srv.Exchange(t.Context(), code, testVerifier, client.ID, client.RedirectURIs[0]); err != nil {
		t.Fatalf("exchange: %v", err)
	}
}

// subscribe stores a subscription as a past sync would.
func (s site) subscribe(t *testing.T, sub Subscription) {
	t.Helper()
	sub.UserID, sub.SubscriptionID = s.user.ID, "sub_mine"
	if err := s.srv.store.SetStripeCustomer(t.Context(), s.user.ID, "cus_mine"); err != nil {
		t.Fatalf("set customer: %v", err)
	}
	if err := s.srv.store.SetStripeSubscription(t.Context(), sub); err != nil {
		t.Fatalf("set subscription: %v", err)
	}
}

func anonymous(srv *Server, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, srv.issuer()+target, nil))
	return rec
}

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
}

func wantText(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("page does not show %q: %s", want, text)
		}
	}
}

// refresh is the page's own meta refresh, empty without one.
func refresh(d dom) string {
	for _, m := range d.with("meta", "http-equiv", "refresh") {
		return attr(m, "content")
	}
	return ""
}

// railwayTestBase is the first-deploy origin: a host that cannot receive
// mail. Contacts must still read @routemate.city on it.
const railwayTestBase = "https://routemate-production-5c4510ff.up.railway.app"

// mailServer is a hosted server serving base, for the contacts tests.
func mailServer(t *testing.T, base string) *Server {
	t.Helper()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return New(store, Options{BaseURL: base})
}

func TestPublicPages(t *testing.T) {
	s := newSite(t)
	for _, target := range []string{"/", "/privacy", "/terms"} {
		t.Run(target, func(t *testing.T) {
			rec := anonymous(s.srv, target)
			wantStatus(t, rec, http.StatusOK)
			d := checkPage(t, s.srv, rec, true)
			for _, link := range []string{"/account", "/privacy", "/terms"} {
				if !slices.Contains(d.links(), link) {
					t.Errorf("no link to %s", link)
				}
			}
		})
	}

	// Each page names the operator's contacts where it has one: the
	// privacy page answers at privacy@, the terms at support@, and no
	// page still writes hello@. Every footer carries the company line.
	// The contacts stay at the mail domain whatever host serves the
	// pages: the first deploy serves a Railway URL, but mail only works
	// at routemate.city.
	for _, base := range []string{"https://routemate.city", railwayTestBase} {
		srv := mailServer(t, base)
		for _, tc := range []struct{ target, mailto string }{
			{"/", ""},
			{"/privacy", "mailto:privacy@routemate.city"},
			{"/terms", "mailto:support@routemate.city"},
		} {
			t.Run("contacts and company in "+tc.target+" on "+base, func(t *testing.T) {
				rec := anonymous(srv, tc.target)
				if body := rec.Body.String(); strings.Contains(body, "hello@") {
					t.Errorf("%s still writes hello@", tc.target)
				}
				d := parseDOM(t, rec)
				var mailtos []string
				for _, a := range d.tags("a") {
					if href := attr(a, "href"); strings.HasPrefix(href, "mailto:") {
						mailtos = append(mailtos, href)
					}
				}
				if tc.mailto != "" && !slices.Contains(mailtos, tc.mailto) {
					t.Errorf("%s mailtos = %v, want %s", tc.target, mailtos, tc.mailto)
				}
				footers := d.tags("footer")
				if len(footers) != 1 {
					t.Fatalf("%s footers = %d, want 1", tc.target, len(footers))
				}
				footer := textOf(footers[0])
				for _, want := range []string{"Endurance Intelligence Ltd", "16803435"} {
					if !strings.Contains(footer, want) {
						t.Errorf("%s footer lacks %q: %q", tc.target, want, footer)
					}
				}
			})
		}
	}

	d := parseDOM(t, anonymous(s.srv, "/"))
	address := d.byID("mcp-url")
	if address == nil || textOf(address) != "https://routemate.city/mcp" {
		t.Error("no connector address to copy")
	}
	for _, plan := range []string{"monthly", "yearly"} {
		if !slices.Contains(d.links(), "/signin?plan="+plan) {
			t.Errorf("no way to start the %s plan", plan)
		}
	}
}

// TestContactsStayAtMailDomain proves every contact the site emits stays
// at the mail domain when another host serves the site: the pages and
// their footer, llms.txt, the structured data and the sign-in mail.
func TestContactsStayAtMailDomain(t *testing.T) {
	srv := mailServer(t, railwayTestBase)
	var bodies []string
	for _, target := range []string{"/", "/privacy", "/terms", "/llms.txt"} {
		rec := anonymous(srv, target)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", target, rec.Code)
		}
		bodies = append(bodies, rec.Body.String())
	}
	home := parseDOM(t, anonymous(srv, "/"))
	for _, script := range home.with("script", "type", "application/ld+json") {
		bodies = append(bodies, textOf(script))
	}
	sender := &ResendSender{
		APIKey:  "test-key",
		From:    "RouteMate <signin@routemate.city>",
		BaseURL: railwayTestBase,
	}
	_, htmlBody, textBody, err := sender.buildSignInEmail(railwayTestBase + "/signin/email/complete?token=test-token")
	if err != nil {
		t.Fatalf("build sign-in email: %v", err)
	}
	bodies = append(bodies, htmlBody, textBody)
	mailto := regexp.MustCompile(`mailto:([^\s"'<>]+)`)
	var contacts []string
	for _, body := range bodies {
		for _, m := range mailto.FindAllStringSubmatch(body, -1) {
			contacts = append(contacts, m[1])
			if !strings.HasSuffix(m[1], "@routemate.city") {
				t.Errorf("contact %q is not at the mail domain", m[1])
			}
		}
	}
	if len(contacts) == 0 {
		t.Fatal("no contacts found to check")
	}
}

// The product's name and address are configured once.
func TestPagesFollowConfig(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	srv := New(store, Options{Name: "Waymark", BaseURL: "https://waymark.example", MailDomain: "waymark.example"})
	for _, target := range []string{"/", "/privacy", "/terms", "/signin", "/nowhere"} {
		d := parseDOM(t, anonymous(srv, target))
		if text := textOf(d.root); strings.Contains(text, "RouteMate") || strings.Contains(text, "routemate.city") || !strings.Contains(text, "Waymark") {
			t.Errorf("%s does not follow the configured name: %s", target, text)
		}
	}
	if got := textOf(parseDOM(t, anonymous(srv, "/")).byID("mcp-url")); got != "https://waymark.example/mcp" {
		t.Errorf("connector address = %q", got)
	}
}

func TestSignInPages(t *testing.T) {
	h, _ := newProviderHarness(t)
	b := newBrowser(h.srv)

	providers := func(t *testing.T, d dom, next string) {
		t.Helper()
		for _, route := range signInRoutes {
			if want := route + "?next=" + url.QueryEscape(next); !slices.Contains(d.links(), want) {
				t.Errorf("no link %q: %v", want, d.links())
			}
		}
	}

	t.Run("sign in", func(t *testing.T) {
		rec := b.get("/signin?next=%2Faccount")
		wantStatus(t, rec, http.StatusOK)
		d := checkPage(t, h.srv, rec, false)
		providers(t, d, "/account")
		form := d.form("/signin/email")
		if form == nil || fields(form)["email"] == nil || fields(form)["csrf_token"] == nil {
			t.Fatal("no email sign-in form")
		}
	})

	t.Run("a plan chosen on the home page is kept", func(t *testing.T) {
		d := parseDOM(t, b.get("/signin?plan=yearly"))
		providers(t, d, "/account?plan=yearly")
	})

	t.Run("invalid email", func(t *testing.T) {
		form := formFields(t, b.get("/signin").Body.String(), "/signin/email")
		form.Set("email", "not-an-email")
		rec := b.post("/signin/email", form)
		wantStatus(t, rec, http.StatusBadRequest)
		d := checkPage(t, h.srv, rec, false)
		input := d.byID("email")
		if input == nil || attr(input, "aria-invalid") != "true" || attr(input, "aria-describedby") == "" || attr(input, "value") != "not-an-email" {
			t.Fatal("the address is not marked wrong and kept")
		}
	})

	t.Run("email sent", func(t *testing.T) {
		form := formFields(t, b.get("/signin?next=%2Faccount").Body.String(), "/signin/email")
		form.Set("email", "sam@example.com")
		rec := b.post("/signin/email", form)
		wantStatus(t, rec, http.StatusSeeOther)
		sent := b.get(rec.Header().Get("Location"))
		wantStatus(t, sent, http.StatusOK)
		d := checkPage(t, h.srv, sent, false)
		wantText(t, d.main(t), "sam@example.com")
		if !slices.Contains(d.links(), "/signin") {
			t.Error("no way to use a different address")
		}
		mails := len(h.sender.link)
		again := formFields(t, sent.Body.String(), "/signin/email")
		if again.Get("email") != "sam@example.com" || again.Get("next") != "/account" {
			t.Fatalf("send again posts %v", again)
		}
		// An immediate resend redirects to the same page without mailing
		// again; past the cooldown it mails.
		resend := b.post("/signin/email", again)
		wantStatus(t, resend, http.StatusSeeOther)
		if len(h.sender.link) != mails {
			t.Error("send it again mailed inside the cooldown")
		}
		if got := b.get(resend.Header().Get("Location")).Body.String(); got != sent.Body.String() {
			t.Error("limited resend page differs from the real send page")
		}
		h.now = h.now.Add(emailResendCooldown)
		wantStatus(t, b.post("/signin/email", again), http.StatusSeeOther)
		if len(h.sender.link) != mails+1 {
			t.Error("send it again sent nothing past the cooldown")
		}
	})

	t.Run("another device confirms the address", func(t *testing.T) {
		link := requestLink(t, h, newBrowser(h.srv), "elsewhere@example.com", "")
		rec := newBrowser(h.srv).get(link)
		wantStatus(t, rec, http.StatusOK)
		d := checkPage(t, h.srv, rec, false)
		if form := d.form("/signin/email/finish"); form == nil || fields(form)["email"] == nil {
			t.Fatal("no field for the address")
		}
	})

	t.Run("expired link", func(t *testing.T) {
		b := newBrowser(h.srv)
		link := requestLink(t, h, b, "oldlink@example.com", "")
		h.now = h.now.Add(EmailLinkLifetime + time.Minute)
		rec := b.get(link)
		wantStatus(t, rec, http.StatusBadRequest)
		d := checkPage(t, h.srv, rec, false)
		if len(d.with("div", "role", "alert")) != 1 {
			t.Error("no alert says why")
		}
		if input := d.byID("email"); input == nil || attr(input, "value") != "oldlink@example.com" {
			t.Error("the address is not filled in to try again")
		}
		if d.form("/signin/email") == nil {
			t.Error("no way to get a new link")
		}
	})

	t.Run("signing in to connect an app", func(t *testing.T) {
		if err := h.srv.store.SetClientName(t.Context(), h.client.ID, "Claude"); err != nil {
			t.Fatal(err)
		}
		next := pathEscapeQuery(authorizeTarget(h.client))
		rec := b.get("/signin?next=" + url.QueryEscape(next))
		wantStatus(t, rec, http.StatusOK)
		d := checkPage(t, h.srv, rec, false)
		wantText(t, textOf(d.tags("h1")[0]), hostOf(h.client.RedirectURIs))
		providers(t, d, next)
	})
}

func TestConsentPages(t *testing.T) {
	s := newSite(t)
	s.subscribe(t, Subscription{Status: "active", Plan: "monthly"})
	_, verified := s.app(t, "https://claude.ai/oauth/metadata", "Claude", "https://claude.ai/api/callback")
	_, unverified := s.app(t, "client_registered", "Claude", "https://my-mcp-client.example.net/cb")

	decision := func(t *testing.T, d dom) {
		t.Helper()
		form := d.form("/authorize")
		if form == nil {
			t.Fatal("no decision form")
		}
		var values []string
		for _, button := range fields(form)["decision"] {
			values = append(values, attr(button, "value"))
		}
		if !slices.Equal(values, []string{"deny", "allow"}) || fields(form)["csrf_token"] == nil {
			t.Fatalf("decision buttons = %v", values)
		}
	}

	// noClaim proves the page never shows the name the app gives itself,
	// whatever the sentence around it says.
	noClaim := func(t *testing.T, d dom) {
		t.Helper()
		if got := d.main(t); strings.Contains(got, "Claude") {
			t.Errorf("consent page shows the app's self-chosen name: %q", got)
		}
	}

	t.Run("consent", func(t *testing.T) {
		rec := s.get(verified)
		wantStatus(t, rec, http.StatusOK)
		d := checkPage(t, s.srv, rec, false)
		wantText(t, d.main(t), "claude.ai", "sam@example.com")
		noClaim(t, d)
		decision(t, d)
		if len(d.with("div", "role", "alert")) != 0 {
			t.Error("a client with a metadata document is warned about")
		}
		if want := "/signin?next=" + url.QueryEscape(verified); !slices.Contains(d.links(), want) {
			t.Errorf("no way to sign in as someone else: %v", d.links())
		}
	})

	t.Run("unverified client", func(t *testing.T) {
		rec := s.get(unverified)
		wantStatus(t, rec, http.StatusOK)
		d := checkPage(t, s.srv, rec, false)
		wantText(t, textOf(d.tags("h1")[0]), "my-mcp-client.example.net")
		alerts := d.with("div", "role", "alert")
		if len(alerts) != 1 {
			t.Fatalf("alerts = %d, want the warning", len(alerts))
		}
		wantText(t, textOf(alerts[0]), "my-mcp-client.example.net")
		noClaim(t, d)
		decision(t, d)
	})

	t.Run("no plan yet", func(t *testing.T) {
		other := site{payer: newPayer(t, s.srv, "new@example.com"), fake: s.fake, now: s.now}
		rec := other.get(verified)
		wantStatus(t, rec, http.StatusOK)
		d := checkPage(t, s.srv, rec, false)
		checkout := d.form("/billing/checkout")
		if checkout == nil || len(fields(checkout)["plan"]) != 2 {
			t.Fatal("no plan picker")
		}
		pending := fields(checkout)["pending"]
		if len(pending) != 1 || !strings.HasPrefix(attr(pending[0], "value"), "/authorize?") {
			t.Fatal("checkout forgets the app being connected")
		}
		deny := d.form("/authorize")
		if deny == nil || attr(fields(deny)["decision"][0], "value") != "deny" || len(fields(deny)["decision"]) != 1 {
			t.Fatal("no way to cancel back to the app")
		}

		form := formFields(t, rec.Body.String(), "/authorize")
		form.Set("decision", "deny")
		back := other.post("/authorize", form)
		if !strings.Contains(back.Header().Get("Location"), "error=access_denied") {
			t.Fatalf("cancel = %d to %q", back.Code, back.Header().Get("Location"))
		}

		form = formFields(t, rec.Body.String(), "/billing/checkout")
		wantStatus(t, other.post("/billing/checkout", form), http.StatusSeeOther)
		calls := s.fake.sent(http.MethodPost, "/v1/checkout/sessions")
		success, err := url.Parse(calls[len(calls)-1].form.Get("success_url"))
		if err != nil || success.Query().Get("pending") != form.Get("pending") {
			t.Fatalf("success_url %q does not lead back to the app", success)
		}
	})

	t.Run("a pending request must be an authorization on this site", func(t *testing.T) {
		other := site{payer: newPayer(t, s.srv, "bad@example.com"), fake: s.fake, now: s.now}
		sessions := len(s.fake.sent(http.MethodPost, "/v1/checkout/sessions"))
		for _, pending := range []string{"https://evil.example/authorize?x=1", "//evil.example", "/account/delete"} {
			rec := other.post("/billing/checkout", url.Values{"plan": {"monthly"}, "pending": {pending}})
			wantStatus(t, rec, http.StatusBadRequest)
			checkPage(t, s.srv, rec, false)
		}
		if got := len(s.fake.sent(http.MethodPost, "/v1/checkout/sessions")); got != sessions {
			t.Error("a bad pending value still reached Checkout")
		}
	})
}

func TestAccountPage(t *testing.T) {
	end := time.Date(2027, 1, 3, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		sub      *Subscription
		comped   bool
		wants    []string
		checkout bool
		portal   bool
	}{
		{name: "no plan", checkout: true, wants: []string{"£1.99", "£19.99"}},
		{name: "active", sub: &Subscription{Status: "active", Plan: "yearly", CurrentPeriodEnd: &end}, portal: true, wants: []string{"£19.99", "3 January 2027"}},
		{name: "past due", sub: &Subscription{Status: "past_due", Plan: "monthly", CurrentPeriodEnd: &end}, portal: true, wants: []string{"£1.99", "3 January 2027"}},
		{name: "cancelling", sub: &Subscription{Status: "active", Plan: "monthly", CurrentPeriodEnd: &end, CancelAt: &end}, portal: true, wants: []string{"£1.99", "3 January 2027"}},
		{name: "complimentary", comped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSite(t)
			if tc.sub != nil {
				s.subscribe(t, *tc.sub)
			}
			if tc.comped {
				if err := s.srv.store.SetComped(t.Context(), s.user.ID, true); err != nil {
					t.Fatal(err)
				}
			}
			rec := s.get("/account")
			wantStatus(t, rec, http.StatusOK)
			d := checkPage(t, s.srv, rec, false)
			wantText(t, d.main(t), append(tc.wants, "sam@example.com")...)
			if got := d.form("/billing/checkout") != nil; got != tc.checkout {
				t.Errorf("offers Checkout = %v, want %v", got, tc.checkout)
			}
			if got := d.form("/billing/portal") != nil; got != tc.portal {
				t.Errorf("offers the portal = %v, want %v", got, tc.portal)
			}
			if got := len(d.with("div", "role", "alert")); got != map[bool]int{true: 1}[tc.name == "past due"] {
				t.Errorf("alerts = %d", got)
			}
			for _, form := range []string{"/account/signout", "/account/keys"} {
				if d.form(form) == nil {
					t.Errorf("no form posting to %s", form)
				}
			}
			if !slices.Contains(d.links(), "/account/delete") {
				t.Error("no way to delete the account")
			}
		})
	}
}

func TestAccountAppsAndKeys(t *testing.T) {
	s := newSite(t)
	claude, _ := s.app(t, "client_claude", "Claude", "https://claude.ai/api/callback")
	chat, _ := s.app(t, "client_chatgpt", "ChatGPT", "https://chatgpt.com/callback")
	*s.now = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s.connect(t, claude)
	if _, err := s.srv.CreateKey(t.Context(), s.user.ID, "Home Assistant"); err != nil {
		t.Fatal(err)
	}
	*s.now = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s.connect(t, chat)
	*s.now = pagesNow
	cookie := signInThroughSession(t, s.srv, s.user)
	s.cookie, s.csrf = cookie, csrfFor(cookie.Value)

	rec := s.get("/account")
	d := checkPage(t, s.srv, rec, false)
	wantText(t, d.main(t), "claude.ai", "28 Nov 2026", "chatgpt.com", "yesterday", "Home Assistant")
	if got := len(d.with("form", "action", "/apps/revoke")); got != 2 {
		t.Fatalf("revoke forms = %d, want one per app", got)
	}

	t.Run("a revoked app is gone and says so once", func(t *testing.T) {
		revoked := s.post("/apps/revoke", url.Values{"client_id": {chat.ID}})
		wantStatus(t, revoked, http.StatusFound)
		after := s.get(revoked.Header().Get("Location"))
		d := checkPage(t, s.srv, after, false)
		status := d.with("div", "role", "status")
		if len(status) != 1 {
			t.Fatalf("no confirmation: %s", after.Body.String())
		}
		wantText(t, textOf(status[0]), "chatgpt.com")
		if got := len(d.with("form", "action", "/apps/revoke")); got != 1 {
			t.Errorf("revoke forms = %d, want only Claude's", got)
		}
		if len(parseDOM(t, s.get("/account?revoked=nonsense")).with("div", "role", "status")) != 0 {
			t.Error("an unknown app is reported disconnected")
		}
	})

	t.Run("a new key is shown on a page of its own", func(t *testing.T) {
		rec := s.post("/account/keys", url.Values{"name": {"Laptop script"}})
		wantStatus(t, rec, http.StatusOK)
		d := checkPage(t, s.srv, rec, false)
		key := d.byID("new-key")
		if key == nil || !keyPattern.MatchString(textOf(key)) {
			t.Fatal("the key is not shown to copy")
		}
		wantText(t, d.main(t), "Laptop script", "https://routemate.city/mcp")
		if !slices.Contains(d.links(), "/account") || d.form("/apps/revoke") != nil {
			t.Error("the key page is not on its own")
		}
	})

	t.Run("a refused key name is marked", func(t *testing.T) {
		long := strings.Repeat("n", 65)
		rec := s.post("/account/keys", url.Values{"name": {long}})
		wantStatus(t, rec, http.StatusBadRequest)
		d := checkPage(t, s.srv, rec, false)
		if input := d.byID("key-name"); input == nil || attr(input, "aria-invalid") != "true" || attr(input, "aria-describedby") == "" {
			t.Fatal("the name field is not marked wrong")
		}
	})

	t.Run("sign out ends the session", func(t *testing.T) {
		wantStatus(t, s.post("/account/signout", url.Values{"csrf_token": {"rm_csrf_forged"}}), http.StatusForbidden)
		wantStatus(t, s.get("/account"), http.StatusOK)
		rec := s.post("/account/signout", nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/signin" {
			t.Fatalf("sign out = %d to %q", rec.Code, rec.Header().Get("Location"))
		}
		wantStatus(t, s.get("/account"), http.StatusFound)
	})
}

func TestAccountDeletionPages(t *testing.T) {
	s := newSite(t)
	claude, _ := s.app(t, "client_claude", "Claude", "https://claude.ai/api/callback")
	chat, _ := s.app(t, "client_chatgpt", "ChatGPT", "https://chatgpt.com/callback")
	grok, _ := s.app(t, "client_grok", "Grok", "https://grok.com/callback")
	for _, client := range []Client{claude, chat, grok} {
		s.connect(t, client)
	}
	s.subscribe(t, Subscription{Status: "active", Plan: "yearly"})
	s.fake.setSubscription("sub_mine", "cus_mine", "active", "active")

	rec := s.get("/account/delete")
	wantStatus(t, rec, http.StatusOK)
	d := checkPage(t, s.srv, rec, false)
	// Three apps read as one list, with the comma before "and".
	wantText(t, d.main(t), "chatgpt.com, claude.ai, and grok.com", "sam@example.com", "yearly")
	box := d.byID("confirm")
	if box == nil || attr(box, "type") != "checkbox" || !hasAttr(box, "required") || hasAttr(box, "checked") {
		t.Fatal("no unticked, required box")
	}
	if !slices.Contains(d.links(), "/account") {
		t.Error("no way to keep the account")
	}

	unticked := s.post("/account/delete", nil)
	wantStatus(t, unticked, http.StatusBadRequest)
	d = checkPage(t, s.srv, unticked, false)
	if box := d.byID("confirm"); box == nil || attr(box, "aria-invalid") != "true" || attr(box, "aria-describedby") == "" {
		t.Fatal("the box is not marked")
	}
	if _, err := s.srv.store.GetUser(t.Context(), s.user.ID); err != nil {
		t.Fatalf("deleted without the box ticked: %v", err)
	}

	form := formFields(t, rec.Body.String(), "/account/delete")
	done := s.post("/account/delete", form)
	if done.Code != http.StatusFound || done.Header().Get("Location") != "/account/deleted" {
		t.Fatalf("delete = %d to %q", done.Code, done.Header().Get("Location"))
	}
	after := anonymous(s.srv, "/account/deleted")
	wantStatus(t, after, http.StatusOK)
	checkPage(t, s.srv, after, false)

	signedOut := anonymous(s.srv, "/account/delete")
	wantStatus(t, signedOut, http.StatusFound)
}

func TestBillingPages(t *testing.T) {
	s := newSite(t)
	if err := s.srv.store.SetStripeCustomer(t.Context(), s.user.ID, "cus_mine"); err != nil {
		t.Fatal(err)
	}
	s.fake.setSubscription("sub_mine", "cus_mine", "active", "active")
	s.fake.setSession("cs_test_paid", "cus_mine", s.user.ID, "sub_mine")
	s.fake.setSession("cs_test_open", "cus_mine", s.user.ID, "")
	_, pending := s.app(t, "https://claude.ai/oauth/metadata", "Claude", "https://claude.ai/api/callback")

	page := func(t *testing.T, target string) dom {
		t.Helper()
		rec := s.get(target)
		wantStatus(t, rec, http.StatusOK)
		return checkPage(t, s.srv, rec, false)
	}

	t.Run("pending checks again a capped number of times", func(t *testing.T) {
		for target, next := range map[string]string{
			"/billing/return?session_id=cs_test_open":        "try=2",
			"/billing/return?session_id=cs_test_open&try=10": "try=11",
		} {
			if got := refresh(page(t, target)); !strings.HasPrefix(got, "3;") || !strings.Contains(got, next) || !strings.Contains(got, "session_id=cs_test_open") {
				t.Errorf("%s refreshes %q, want one with %s", target, got, next)
			}
		}
		for _, target := range []string{
			"/billing/return?session_id=cs_test_open&try=11",
			"/billing/return?session_id=cs_test_open&auto=0",
		} {
			d := page(t, target)
			if got := refresh(d); got != "" {
				t.Errorf("%s still refreshes: %q", target, got)
			}
			if !slices.Contains(d.links(), "/billing/return?session_id=cs_test_open") {
				t.Errorf("%s: no way to check again: %v", target, d.links())
			}
		}
		if !slices.Contains(page(t, "/billing/return?session_id=cs_test_open").links(), "/billing/return?auto=0&session_id=cs_test_open") {
			t.Error("no way to stop checking")
		}
	})

	t.Run("success", func(t *testing.T) {
		d := page(t, "/billing/return?session_id=cs_test_paid")
		wantText(t, d.main(t), "£1.99", "January 2027")
		if !slices.Contains(d.links(), "/#connect") || refresh(d) != "" {
			t.Error("no next step after paying")
		}
	})

	t.Run("success while connecting an app", func(t *testing.T) {
		d := page(t, "/billing/return?session_id=cs_test_paid&pending="+url.QueryEscape(pending))
		if !slices.Contains(d.links(), pending) {
			t.Errorf("no way back to the app: %v", d.links())
		}
		wantText(t, d.main(t), "claude.ai")
		bad := s.get("/billing/return?session_id=cs_test_paid&pending=" + url.QueryEscape("https://evil.example/"))
		wantStatus(t, bad, http.StatusBadRequest)
	})

	t.Run("cancelled", func(t *testing.T) {
		d := page(t, "/billing/cancelled")
		if !slices.Contains(d.links(), "/account#plan-h") {
			t.Error("no way to choose a plan")
		}
		wantStatus(t, s.post("/billing/checkout", url.Values{"plan": {"monthly"}}), http.StatusConflict)
	})
}

func TestErrorPages(t *testing.T) {
	s := newSite(t)
	for target, status := range map[string]int{
		"/nowhere":                          http.StatusNotFound,
		"/authorize?response_type=code":     http.StatusBadRequest,
		"/authorize?response_type=token":    http.StatusBadRequest,
		"/billing/return":                   http.StatusBadRequest,
		"/signin/email/complete?token=nope": http.StatusBadRequest,
	} {
		t.Run(target, func(t *testing.T) {
			rec := s.get(target)
			wantStatus(t, rec, status)
			checkPage(t, s.srv, rec, false)
		})
	}
}

// A client picks its own name, so every page names it by a host: the one that
// published its metadata document, even when it sends the user elsewhere.
func TestAppsAreNamedByHost(t *testing.T) {
	s := newSite(t)
	client, authorize := s.app(t, "https://impostor.example/client.json", "Claude", "https://claude.ai/api/callback")
	const host = "impostor.example"

	page := func(t *testing.T, rec *httptest.ResponseRecorder) dom {
		t.Helper()
		wantStatus(t, rec, http.StatusOK)
		return checkPage(t, s.srv, rec, false)
	}
	namedByHost := func(t *testing.T, text string) {
		t.Helper()
		if !strings.Contains(text, host) || strings.Contains(text, "Claude") {
			t.Errorf("named %q, want %s", text, host)
		}
	}
	byClass := func(d dom, class string) []*html.Node {
		return d.all(func(n *html.Node) bool { return attr(n, "class") == class })
	}

	t.Run("sign in", func(t *testing.T) {
		d := page(t, anonymous(s.srv, "/signin?next="+url.QueryEscape(authorize)))
		namedByHost(t, textOf(d.tags("h1")[0]))
	})
	t.Run("choosing a plan", func(t *testing.T) {
		namedByHost(t, textOf(page(t, s.get(authorize)).tags("h1")[0]))
	})
	s.subscribe(t, Subscription{Status: "active", Plan: "monthly"})
	t.Run("consent", func(t *testing.T) {
		d := page(t, s.get(authorize))
		namedByHost(t, textOf(d.tags("h1")[0]))
		if got := d.main(t); strings.Contains(got, "Claude") {
			t.Errorf("consent page shows the app's self-chosen name: %q", got)
		}
	})
	t.Run("back from paying", func(t *testing.T) {
		s.fake.setSubscription("sub_mine", "cus_mine", "active", "active")
		s.fake.setSession("cs_test_paid", "cus_mine", s.user.ID, "sub_mine")
		d := page(t, s.get("/billing/return?session_id=cs_test_paid&pending="+url.QueryEscape(authorize)))
		namedByHost(t, d.main(t))
	})
	s.connect(t, client)
	t.Run("connected apps", func(t *testing.T) {
		d := page(t, s.get("/account"))
		titles := byClass(d, "row-title")
		if len(titles) != 1 || textOf(titles[0]) != host {
			t.Fatalf("app rows are not titled %s", host)
		}
		if got := textOf(byClass(d, "row-meta")[0]); strings.Contains(got, "Claude") {
			t.Errorf("app row meta names the claim: %q", got)
		}
	})
	t.Run("deleting", func(t *testing.T) {
		namedByHost(t, page(t, s.get("/account/delete")).main(t))
	})
	t.Run("revoked", func(t *testing.T) {
		rec := s.post("/apps/revoke", url.Values{"client_id": {client.ID}})
		wantStatus(t, rec, http.StatusFound)
		status := page(t, s.get(rec.Header().Get("Location"))).with("div", "role", "status")
		if len(status) != 1 {
			t.Fatal("no confirmation")
		}
		namedByHost(t, textOf(status[0]))
	})
}
