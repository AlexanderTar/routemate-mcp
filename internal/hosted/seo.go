package hosted

import (
	"encoding/json/v2"
	"encoding/xml"
	"io"
	"net/http"
	"strings"
)

// publicPage is a page search engines may keep.
type publicPage struct {
	Path, Name string
	// About says what the page is for; empty is the home page's.
	About string
}

// publicPages are all of them: the sitemap and llms.txt list these and no
// other.
var publicPages = []publicPage{
	{Path: "/", Name: "Home"},
	{Path: "/privacy", Name: "Privacy policy", About: "What the hosted service keeps about you, why, and for how long. Planned routes stay in memory for up to 2 hours and are never written to disk or logs."},
	{Path: "/terms", Name: "Terms of use", About: "The terms for the hosted service: plans, billing, cancelling, and the limits of journey data."},
}

// summary is what the product does, in one sentence.
const summary = "Live London journey planning for your AI assistant, showing broken lifts, step-free access, diversions, closures, and crowding on each route."

const apacheLicence = "https://www.apache.org/licenses/LICENSE-2.0"

// head is what a public page tells search engines and link previews.
type head struct {
	Description, Canonical, Image, ImageAlt string
	// Data is the page's JSON-LD, if it has any.
	Data any
}

func (s *Server) headOf(p publicPage) *head {
	site := s.site()
	h := &head{
		Description: site.Name + ": " + p.About,
		Canonical:   site.BaseURL + p.Path,
		Image:       site.BaseURL + "/static/img/og.png",
		ImageAlt:    site.Name + ": " + tagline,
	}
	if p.Path == "/" {
		h.Description, h.Data = site.Name+": "+summary, s.structuredData()
	}
	return h
}

// structuredData describes the product and its source code to search
// engines.
func (s *Server) structuredData() any {
	site, prices := s.site(), s.prices()
	amount := func(pence int) string { return strings.TrimPrefix(pounds(pence), "£") }
	offer := func(name, price string) map[string]any {
		return map[string]any{"@type": "Offer", "name": name, "price": price, "priceCurrency": "GBP", "url": site.BaseURL + "/#pricing"}
	}
	return map[string]any{
		"@context": "https://schema.org",
		"@graph": []any{
			map[string]any{
				"@type":               "SoftwareApplication",
				"@id":                 site.BaseURL + "/#app",
				"name":                site.Name,
				"url":                 site.BaseURL + "/",
				"description":         summary,
				"applicationCategory": "TravelApplication",
				"operatingSystem":     "Any",
				"offers": []any{
					offer("Hosted, billed monthly", amount(prices.Monthly)),
					offer("Hosted, billed yearly", amount(prices.Yearly)),
					offer("Self-hosted", "0"),
				},
			},
			map[string]any{
				"@type":               "SoftwareSourceCode",
				"@id":                 site.BaseURL + "/#source",
				"name":                site.Name + " server",
				"codeRepository":      site.SourceURL,
				"license":             apacheLicence,
				"programmingLanguage": "Go",
				"targetProduct":       map[string]any{"@id": site.BaseURL + "/#app"},
			},
		},
	}
}

// robots.txt keeps crawlers off pages about one person. /signin and /account,
// which redirects there, stay open so crawlers can read their noindex; the
// steps below them stay closed. /account/delete covers /account/deleted.
func (s *Server) serveRobots(w http.ResponseWriter, _ *http.Request) {
	private := []string{"/account/delete", "/apps", "/authorize", "/signin/sent", "/signin/email/complete"}
	if s.idp != nil {
		// Each provider's start and, below it, its callback.
		for _, p := range s.idp.providers {
			private = append(private, "/signin/"+p.name)
		}
	}
	if s.billing != nil {
		private = append(private, "/billing/return", "/billing/cancelled")
	}
	text := "User-agent: *\nAllow: /\n"
	for _, path := range private {
		text += "Disallow: " + path + "\n"
	}
	writeText(w, "text/plain; charset=utf-8", text+"\nSitemap: "+s.issuer()+"/sitemap.xml\n")
}

func (s *Server) serveSitemap(w http.ResponseWriter, _ *http.Request) {
	type location struct {
		Loc string `xml:"loc"`
	}
	sitemap := struct {
		XMLName xml.Name   `xml:"http://www.sitemaps.org/schemas/sitemap/0.9 urlset"`
		URLs    []location `xml:"url"`
	}{}
	for _, p := range publicPages {
		sitemap.URLs = append(sitemap.URLs, location{s.issuer() + p.Path})
	}
	out, err := xml.MarshalIndent(sitemap, "", "  ")
	if err != nil {
		http.Error(w, "something went wrong", http.StatusInternalServerError)
		return
	}
	writeText(w, "application/xml; charset=utf-8", xml.Header+string(out)+"\n")
}

// llms.txt is the short factual account of the product for AI assistants.
func (s *Server) serveLLMs(w http.ResponseWriter, _ *http.Request) {
	site := s.site()
	var links strings.Builder
	for _, p := range publicPages {
		links.WriteString("- [" + p.Name + "](" + site.BaseURL + p.Path + ")\n")
	}
	writeText(w, "text/plain; charset=utf-8", "# "+site.Name+`

> `+summary+`

`+site.Name+` is an MCP server and connector for London journey planning. It works with assistants that support MCP connectors, such as Claude, ChatGPT, Grok, and Muse. It is independent: it is not affiliated with or endorsed by Transport for London. It uses TfL open data, and journey times and issues can be wrong or late. Planned routes stay in memory for up to 2 hours and are never written to disk or logs.

## Pricing

- Hosted, billed monthly: `+site.Monthly+` a month, including VAT where it applies
- Hosted, billed yearly: `+site.Yearly+` a year, including VAT where it applies
- Self-hosted: free, open source under Apache-2.0, with your own free TfL API key

## Links

`+links.String()+`- [Connector address](`+site.MCPURL+`): add it to your assistant as a custom connector, then sign in
- [Source code](`+site.SourceURL+`)
- [Documentation](`+site.SourceURL+`#readme)
`)
}

func (s *Server) serveManifest(w http.ResponseWriter, _ *http.Request) {
	site := s.site()
	icon := func(size string) map[string]string {
		return map[string]string{"src": "/static/img/icon-" + size + ".png", "sizes": size + "x" + size, "type": "image/png"}
	}
	// The large icon is full bleed with its mark inside the safe zone, so
	// launchers may also crop it to their own shape.
	large := icon("512")
	large["purpose"] = "any maskable"
	out, err := json.Marshal(map[string]any{
		"name": site.Name, "short_name": site.Name, "description": tagline,
		"start_url": "/", "display": "browser",
		"background_color": "#ffffff", "theme_color": "#ffffff",
		"icons": []any{icon("192"), large},
	}, json.Deterministic(true))
	if err != nil {
		http.Error(w, "something went wrong", http.StatusInternalServerError)
		return
	}
	writeText(w, "application/manifest+json", string(out))
}

// writeText serves a generated file. Like the static files it changes only
// with a release or the configuration.
func writeText(w http.ResponseWriter, contentType, text string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = io.WriteString(w, text)
}
