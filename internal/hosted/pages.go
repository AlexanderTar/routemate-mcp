package hosted

import (
	"bytes"
	"cmp"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

// The facts about the product the pages state besides its name and address.
const (
	defaultName = "RouteMate"
	// defaultBaseURL is the public origin when none is configured. The
	// pages share it through Server.issuer; contacts use the mail
	// domain instead.
	defaultBaseURL = "https://routemate.city"
	// defaultMailDomain is where contact mail goes. Mail only works at
	// the mail domain (Cloudflare Email Routing); the pages may be
	// served from anywhere, including a Railway URL on first deploy.
	defaultMailDomain = "routemate.city"
	tagline           = "London journeys for your AI assistant"
	sourceURL         = "https://github.com/AlexanderTar/routemate-mcp"
	// legalEffective dates the privacy policy and terms. Change it with them.
	legalEffective = "4 December 2026"
)

// companyLine names the operator in every footer, from the Companies
// House register. The non-breaking spaces keep the company number with its
// label and the postcode together; the hyphen stays plain ASCII so the
// text email copies cleanly.
const companyLine = "Endurance Intelligence Ltd, registered in England and Wales, company number\u00a016803435. Registered office: 3rd Floor, 86-90 Paul Street, London, England, EC2A\u00a04NE."

// companyLineHTML is companyLine for HTML footers: the street address rides
// in a nowrap span so 86-90 never splits, with non-breaking spaces keeping
// the company number with its label and the postcode together.
func companyLineHTML() template.HTML {
	s := strings.ReplaceAll(companyLine, "\u00a0", "&nbsp;")
	s = strings.ReplaceAll(s, "86-90 Paul Street", `<span style="white-space:nowrap">86-90 Paul Street</span>`)
	return template.HTML(s)
}

// Pricing is what the plans cost, in pence, VAT included.
type Pricing struct{ Monthly, Yearly int }

var defaultPricing = Pricing{Monthly: 199, Yearly: 1999}

func pounds(pence int) string { return fmt.Sprintf("£%d.%02d", pence/100, pence%100) }

// siteView is what every page can say about the site.
type siteView struct {
	Name, Host, BaseURL, MCPURL, SourceURL, PrivacyEmail, SupportEmail, CompanyLine, CLICommand, Effective string
	// CompanyLineHTML is companyLine for HTML footers, with the street
	// address in a nowrap span.
	CompanyLineHTML template.HTML

	Monthly, Yearly string
	// Saving is how much cheaper a year is than twelve months, in per cent,
	// and PerMonth is the yearly price as a monthly one.
	Saving   int
	PerMonth string
}

func (s *Server) prices() Pricing { return cmp.Or(s.pricing, defaultPricing) }

func (s *Server) site() siteView {
	name, base, prices := cmp.Or(s.name, defaultName), s.issuer(), s.prices()
	host := base
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		host = u.Host
	}
	mail := cmp.Or(s.mailDomain, defaultMailDomain)
	mcp := base + "/mcp"
	connector := strings.ToLower(strings.Join(strings.Fields(name), "-"))
	year := prices.Monthly * 12
	return siteView{
		Name: name, Host: host, BaseURL: base, MCPURL: mcp,
		SourceURL: sourceURL, PrivacyEmail: "privacy@" + mail, SupportEmail: "support@" + mail,
		CompanyLine: companyLine, Effective: legalEffective,
		CompanyLineHTML: companyLineHTML(),
		CLICommand:      "claude mcp add --transport http " + connector + " " + mcp,
		Monthly:         pounds(prices.Monthly),
		Yearly:          pounds(prices.Yearly),
		Saving:          ((year-prices.Yearly)*100 + year/2) / max(year, 1),
		PerMonth:        pounds((prices.Yearly + 6) / 12),
	}
}

// page is the data of the layout around one page's own template.
type page struct {
	Site  siteView
	Title string
	// Layout is landing, card or narrow.
	Layout string
	// Nav is what the header offers: landing, account, signin or nothing.
	Nav string
	// Head is set on the pages search engines may keep.
	Head *head
	// Refresh is where the page goes by itself, after RefreshSeconds, or
	// three seconds when that is zero. The check-your-email page waits
	// out the resend cooldown instead.
	Refresh string
	// RefreshSeconds is the delay before Refresh, in seconds.
	RefreshSeconds int
	Body           any
}

var templateFuncs = template.FuncMap{
	"icon":    icon,
	"googleG": googleG,
	"list":    func(items ...string) []string { return items },
	"pair":    func(a, b string) []string { return []string{a, b} },
	// legs are a route's mode and label pairs.
	"legs": func(items ...string) (legs [][]string) {
		for i := 0; i+1 < len(items); i += 2 {
			legs = append(legs, items[i:i+2])
		}
		return legs
	},
	"picker": func(site siteView, selected string) any {
		return struct {
			Site     siteView
			Selected string
		}{site, selected}
	},
}

// pageTemplates maps a page's name to the layout with that page's content.
var pageTemplates = parsePages()

func parsePages() map[string]*template.Template {
	layout := template.Must(template.New("").Funcs(templateFuncs).ParseFS(templateFiles, "templates/layout.html"))
	files, err := fs.Glob(templateFiles, "templates/*.html")
	if err != nil {
		panic(err)
	}
	pages := map[string]*template.Template{}
	for _, file := range files {
		if name := strings.TrimSuffix(path.Base(file), ".html"); name != "layout" {
			pages[name] = template.Must(template.Must(layout.Clone()).ParseFS(templateFiles, file))
		}
	}
	return pages
}

// writePage renders one page. A page that is not public gets the site's name
// after its title.
func (s *Server) writePage(w http.ResponseWriter, status int, name string, p page) {
	p.Site = s.site()
	p.Layout = cmp.Or(p.Layout, "card")
	if p.Head == nil {
		p.Title += " · " + p.Site.Name
	}
	var out bytes.Buffer
	if err := pageTemplates[name].ExecuteTemplate(&out, "layout", p); err != nil {
		slog.Error("page failed", "page", name, "error", err)
		http.Error(w, "something went wrong", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(out.Bytes())
}

// result is a page that says how something ended and where to go next.
type result struct {
	// Tone is success, neutral or danger; Icon names the drawing.
	Tone, Icon, Title, Lede string
	Facts                   []fact
	Actions                 []action
	Hint                    string
	// Contact adds the support address to the hint.
	Contact bool
}

type fact struct{ Label, Value string }

// action is a link drawn as a button. After is an icon behind the label.
type action struct{ Label, URL, Class, Icon, After string }

var (
	toAccount = action{Label: "Your account", URL: "/account", Class: "btn--primary"}
	toHome    = action{Label: "Home", URL: "/", Class: "btn--secondary"}
	toSignIn  = action{Label: "Sign in", URL: "/signin", Class: "btn--primary"}
)

func (s *Server) writeResult(w http.ResponseWriter, status int, nav string, body result) {
	s.writePage(w, status, "result", page{Title: body.Title, Nav: nav, Body: body})
}

// writeProblem is a request this site cannot serve.
func (s *Server) writeProblem(w http.ResponseWriter, status int, title, lede string) {
	s.writeResult(w, status, "signin", result{
		Tone: "danger", Icon: "alert", Title: title, Lede: lede,
		Actions: []action{toAccount, toHome},
	})
}

func (s *Server) writeBadAuthorize(w http.ResponseWriter) {
	s.writeProblem(w, http.StatusBadRequest, "This link doesn't work",
		"The app sent a request we can't accept. Start again from your assistant, or go to your account.")
}

func (s *Server) serveHome(w http.ResponseWriter, _ *http.Request) {
	site := s.site()
	s.writePage(w, http.StatusOK, "landing", page{
		Title: site.Name + " · MCP server for London journey planning", Layout: "landing", Nav: "landing", Head: s.headOf(publicPages[0]),
	})
}

// serveLegal serves the privacy policy or the terms.
func (s *Server) serveLegal(name string, p publicPage) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		s.writePage(w, http.StatusOK, name, page{
			Title: s.site().Name + " · " + p.Name, Layout: "narrow", Nav: "signin", Head: s.headOf(p),
		})
	}
}

func (s *Server) serveNotFound(w http.ResponseWriter, _ *http.Request) {
	s.writeProblem(w, http.StatusNotFound, "Page not found", "There is nothing at this address.")
}

// serveStatic serves the stylesheet, fonts and images built into the binary.
// They change only with a release, so browsers may keep them for a while.
func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if info, err := fs.Stat(staticFiles, name); err != nil || info.IsDir() {
		s.serveNotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeFileFS(w, r, staticFiles, name)
}

// serveRootIcon serves an icon at the root, where browsers and crawlers ask
// for it, with the bytes of the file under /static/img/. The ICO's type is
// set here because not every system's MIME table has it.
func (s *Server) serveRootIcon(w http.ResponseWriter, r *http.Request) {
	if path.Ext(r.URL.Path) == ".ico" {
		w.Header().Set("Content-Type", "image/x-icon")
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeFileFS(w, r, staticFiles, "static/img"+r.URL.Path)
}

// appHost is how pages name a client, with the letter of its tile: the host
// that published its metadata document (an https id), or for a client that
// registered itself, which is unverified, the host it sends the user back to.
// A client chooses its own name, so pages never show it and name the client
// by a host instead.
func appHost(clientID, redirectHost string) (host, initial string, unverified bool) {
	if host := documentHost(clientID); host != "" {
		return host, initialOf(host), false
	}
	return redirectHost, "?", true
}

// hostOf is the host of the first of a client's redirect addresses.
func hostOf(redirectURIs []string) string {
	if len(redirectURIs) == 0 {
		return ""
	}
	u, err := url.Parse(redirectURIs[0])
	if err != nil {
		return ""
	}
	return u.Host
}

func initialOf(name string) string {
	first, _ := utf8.DecodeRuneInString(name)
	return string(unicode.ToUpper(first))
}

// pendingClient reads an authorization request to come back to after paying,
// and the client it is for. Only a request on this site's own consent page
// passes.
func (s *Server) pendingClient(r *http.Request, pending string) (Client, bool) {
	u, err := url.Parse(pending)
	if err != nil || safeNext(pending) != pending || !strings.HasPrefix(pending, "/authorize?") {
		return Client{}, false
	}
	client, err := s.store.GetClient(r.Context(), u.Query().Get("client_id"))
	return client, err == nil
}

// longDate and shortDate say a day as it is in London.
func longDate(t time.Time) string { return t.In(ref.London()).Format("2 January 2006") }

func shortDate(t time.Time) string { return t.In(ref.London()).Format("2 Jan 2006") }

// recently is shortDate, or today or yesterday.
func (s *Server) recently(t time.Time) string {
	now := s.clock().In(ref.London())
	switch shortDate(t) {
	case shortDate(now):
		return "today"
	case shortDate(now.AddDate(0, 0, -1)):
		return "yesterday"
	}
	return shortDate(t)
}

// sentence joins names as English does, with the comma before "and".
func sentence(names []string) string {
	switch n := len(names); n {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	default:
		return strings.Join(names[:n-1], ", ") + ", and " + names[n-1]
	}
}
