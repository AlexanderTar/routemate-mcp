package hosted

import (
	"bytes"
	"encoding/binary"
	"encoding/json/v2"
	"encoding/xml"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const crawlBase = "https://routemate.city"

var publicPaths = []string{"/", "/privacy", "/terms"}

// privatePaths are pages about one person.
var privatePaths = []string{
	"/account", "/account/delete", "/account/deleted", "/apps", "/authorize",
	"/signin", "/signin/google", "/signin/sent", "/signin/email/complete",
	"/billing/return", "/billing/cancelled",
}

// seoServer is a server with prices unlike the real ones, so a price written
// by hand anywhere shows up.
func seoServer(t *testing.T) *Server {
	t.Helper()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return New(store, Options{
		BaseURL: crawlBase,
		Pricing: Pricing{Monthly: 345, Yearly: 3450},
		Stripe:  StripeConfig{SecretKey: "sk_test_x", apiURL: "http://127.0.0.1:0"},
		SignIn: SignInConfig{
			FirebaseAPIKey: "test-key",
			Google:         GoogleConfig{ClientID: "test-client", ClientSecret: "test-secret"},
		},
	})
}

// fetch gets an address of the whole site: the pages, and the connector
// beside them.
func fetch(t *testing.T, srv *Server, address string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	mux.Handle("/", srv)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, address, nil))
	return rec
}

// wantServed proves an address of this site answers.
func wantServed(t *testing.T, srv *Server, address string) *httptest.ResponseRecorder {
	t.Helper()
	address, _, _ = strings.Cut(address, "#")
	if !strings.HasPrefix(address, crawlBase+"/") {
		t.Fatalf("%q is not on this site", address)
	}
	rec := fetch(t, srv, address)
	if rec.Code == http.StatusNotFound {
		t.Errorf("%s is not found", address)
	}
	return rec
}

// meta is the content of the one meta tag with the name or property.
func (d dom) meta(t *testing.T, name string) string {
	t.Helper()
	found := append(d.with("meta", "name", name), d.with("meta", "property", name)...)
	if len(found) != 1 || attr(found[0], "content") == "" {
		t.Errorf("meta %s: %d tags", name, len(found))
		return ""
	}
	return attr(found[0], "content")
}

// link is the href of the one link with the relation.
func (d dom) link(t *testing.T, rel string) string {
	t.Helper()
	found := d.with("link", "rel", rel)
	if len(found) != 1 {
		t.Errorf("link %s: %d tags", rel, len(found))
		return ""
	}
	return attr(found[0], "href")
}

func TestPublicPageMetadata(t *testing.T) {
	srv := seoServer(t)
	descriptions := map[string]bool{}
	for _, path := range publicPaths {
		t.Run(path, func(t *testing.T) {
			d := parseDOM(t, fetch(t, srv, crawlBase+path))
			title := textOf(d.tags("title")[0])
			if !strings.HasPrefix(title, "RouteMate · ") {
				t.Errorf("title = %q", title)
			}
			canonical := d.link(t, "canonical")
			if canonical != crawlBase+path {
				t.Errorf("canonical = %q", canonical)
			}
			description := d.meta(t, "description")
			if descriptions[description] {
				t.Errorf("description %q is used twice", description)
			}
			descriptions[description] = true
			for name, want := range map[string]string{
				"og:url": canonical, "og:title": title, "og:description": description,
				"og:type": "website", "og:site_name": "RouteMate", "twitter:card": "summary_large_image",
			} {
				if got := d.meta(t, name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			d.meta(t, "og:image:alt")
			image := wantServed(t, srv, d.meta(t, "og:image"))
			if size, err := png.DecodeConfig(image.Body); err != nil || size.Width != 1200 || size.Height != 630 {
				t.Errorf("sharing image = %dx%d, %v; want a 1200x630 PNG", size.Width, size.Height, err)
			}
			for _, rel := range []string{"apple-touch-icon", "manifest"} {
				wantServed(t, srv, crawlBase+d.link(t, rel))
			}
			// The ICO comes first, for browsers that read no SVG.
			var icons []string
			for _, link := range d.with("link", "rel", "icon") {
				icons = append(icons, attr(link, "href")+" "+attr(link, "sizes"))
				wantServed(t, srv, crawlBase+attr(link, "href"))
			}
			if want := []string{"/favicon.ico any", "/static/img/favicon.svg "}; !slices.Equal(icons, want) {
				t.Errorf("icon links = %q, want %q", icons, want)
			}
		})
	}

	var manifest struct {
		Name  string `json:"name"`
		Icons []struct {
			Src     string `json:"src"`
			Sizes   string `json:"sizes"`
			Purpose string `json:"purpose"`
		} `json:"icons"`
	}
	rec := fetch(t, srv, crawlBase+"/site.webmanifest")
	if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil || manifest.Name != "RouteMate" || len(manifest.Icons) == 0 {
		t.Fatalf("manifest = %d %q, %v", rec.Code, rec.Body.String(), err)
	}
	for _, icon := range manifest.Icons {
		wantServed(t, srv, crawlBase+icon.Src)
		// The large art is full bleed with its mark inside the safe zone.
		if icon.Sizes == "512x512" && icon.Purpose != "any maskable" {
			t.Errorf("512 icon purpose = %q", icon.Purpose)
		}
	}
}

// Browsers and crawlers ask for icons at the root whatever the pages link.
func TestRootIcons(t *testing.T) {
	srv := seoServer(t)
	for _, tt := range []struct{ path, contentType, sameAs string }{
		{path: "/favicon.ico", contentType: "image/x-icon"},
		{path: "/favicon.svg", contentType: "image/svg+xml", sameAs: "/static/img/favicon.svg"},
		{path: "/apple-touch-icon.png", contentType: "image/png", sameAs: "/static/img/apple-touch-icon.png"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			rec := fetch(t, srv, crawlBase+tt.path)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != tt.contentType {
				t.Fatalf("%s = %d %q, want 200 %q", tt.path, rec.Code, rec.Header().Get("Content-Type"), tt.contentType)
			}
			if got := rec.Header().Get("Cache-Control"); got != "public, max-age=3600" {
				t.Errorf("Cache-Control = %q", got)
			}
			if rec.Body.Len() == 0 {
				t.Fatal("empty body")
			}
			if tt.sameAs != "" && !bytes.Equal(rec.Body.Bytes(), fetch(t, srv, crawlBase+tt.sameAs).Body.Bytes()) {
				t.Errorf("%s differs from %s", tt.path, tt.sameAs)
			}
		})
	}
}

// An ICO is a six-byte header (reserved, type 1, count), then a sixteen-byte
// entry per image: width, height, ..., length at 8 and offset at 12.
func TestFaviconSizes(t *testing.T) {
	ico := fetch(t, seoServer(t), crawlBase+"/favicon.ico").Body.Bytes()
	if len(ico) < 6 || !bytes.Equal(ico[:4], []byte{0, 0, 1, 0}) {
		t.Fatalf("not an ICO: % x", ico[:min(len(ico), 16)])
	}
	count := int(binary.LittleEndian.Uint16(ico[4:]))
	if len(ico) < 6+16*count {
		t.Fatalf("directory of %d images is cut short", count)
	}
	var sizes []string
	for i := range count {
		entry := ico[6+16*i:]
		sizes = append(sizes, fmt.Sprintf("%dx%d", entry[0], entry[1]))
		length, offset := binary.LittleEndian.Uint32(entry[8:]), binary.LittleEndian.Uint32(entry[12:])
		if length == 0 || uint64(offset)+uint64(length) > uint64(len(ico)) {
			t.Errorf("image %d: %d bytes at %d in a file of %d", i, length, offset, len(ico))
		}
	}
	slices.Sort(sizes)
	if want := []string{"16x16", "32x32", "48x48"}; !slices.Equal(sizes, want) {
		t.Errorf("sizes = %v, want %v", sizes, want)
	}
}

// The prices in the structured data, on the page and in llms.txt come from
// the one configuration.
func TestPricesAgree(t *testing.T) {
	srv := seoServer(t)
	home := parseDOM(t, fetch(t, srv, crawlBase+"/"))
	scripts := home.with("script", "type", "application/ld+json")
	if len(scripts) != 1 || scripts[0].FirstChild == nil {
		t.Fatalf("JSON-LD blocks = %d", len(scripts))
	}
	var data struct {
		Context string `json:"@context"`
		Graph   []struct {
			Type    string `json:"@type"`
			URL     string `json:"url"`
			License string `json:"license"`
			Repo    string `json:"codeRepository"`
			Offers  []struct {
				Type     string `json:"@type"`
				Price    string `json:"price"`
				Currency string `json:"priceCurrency"`
			} `json:"offers"`
		} `json:"@graph"`
	}
	if err := json.Unmarshal([]byte(scripts[0].FirstChild.Data), &data); err != nil {
		t.Fatalf("JSON-LD does not parse: %v: %s", err, scripts[0].FirstChild.Data)
	}
	if data.Context != "https://schema.org" {
		t.Errorf("@context = %q", data.Context)
	}
	var offers, types []string
	for _, node := range data.Graph {
		types = append(types, node.Type)
		for _, offer := range node.Offers {
			offers = append(offers, offer.Type+" "+offer.Price+" "+offer.Currency)
		}
		if node.Type == "SoftwareSourceCode" && (!strings.Contains(node.License, "apache.org/licenses/LICENSE-2.0") || node.Repo != sourceURL) {
			t.Errorf("source code: licence %q, repository %q", node.License, node.Repo)
		}
	}
	if !slices.Equal(types, []string{"SoftwareApplication", "SoftwareSourceCode"}) {
		t.Errorf("types = %v", types)
	}
	if want := []string{"Offer 3.45 GBP", "Offer 34.50 GBP", "Offer 0 GBP"}; !slices.Equal(offers, want) {
		t.Errorf("offers = %v, want %v", offers, want)
	}

	for name, text := range map[string]string{
		"home page": home.main(t),
		"terms":     parseDOM(t, fetch(t, srv, crawlBase+"/terms")).main(t),
		"llms.txt":  fetch(t, srv, crawlBase+"/llms.txt").Body.String(),
	} {
		prices := regexp.MustCompile(`£\d+\.\d\d`).FindAllString(text, -1)
		slices.Sort(prices)
		prices = slices.Compact(prices)
		// £2.88 is the yearly price by the month.
		if !slices.Contains(prices, "£3.45") || !slices.Contains(prices, "£34.50") {
			t.Errorf("%s prices = %v", name, prices)
		}
		for _, price := range prices {
			if !slices.Contains([]string{"£3.45", "£34.50", "£2.88"}, price) {
				t.Errorf("%s shows %s, which is not configured", name, price)
			}
		}
	}
}

func TestCrawlFiles(t *testing.T) {
	srv := seoServer(t)
	file := func(t *testing.T, name, contentType string) string {
		t.Helper()
		rec := fetch(t, srv, crawlBase+name)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), contentType) {
			t.Fatalf("%s = %d %q", name, rec.Code, rec.Header().Get("Content-Type"))
		}
		return rec.Body.String()
	}
	private := func(address string) bool {
		path := strings.TrimPrefix(address, crawlBase)
		return slices.ContainsFunc(privatePaths, func(p string) bool {
			return path == p || strings.HasPrefix(path, p+"/") || strings.HasPrefix(path, p+"?")
		})
	}

	t.Run("robots.txt", func(t *testing.T) {
		var disallowed []string
		var sitemaps []string
		for line := range strings.Lines(file(t, "/robots.txt", "text/plain")) {
			key, value, _ := strings.Cut(strings.TrimSpace(line), ": ")
			switch key {
			case "Disallow":
				disallowed = append(disallowed, value)
				wantServed(t, srv, crawlBase+value)
			case "Allow":
				wantServed(t, srv, crawlBase+value)
			case "Sitemap":
				sitemaps = append(sitemaps, value)
				wantServed(t, srv, value)
			}
		}
		if !slices.Equal(sitemaps, []string{crawlBase + "/sitemap.xml"}) {
			t.Errorf("sitemaps = %v", sitemaps)
		}
		closed := func(path string) bool {
			return slices.ContainsFunc(disallowed, func(rule string) bool { return strings.HasPrefix(path, rule) })
		}
		// A crawler has to read these to see that they ask not to be kept.
		// /account sends one that is not signed in on to /signin.
		readable := []string{"/signin", "/account"}
		for _, path := range readable {
			address, rec := path, fetch(t, srv, crawlBase+path)
			if rec.Code == http.StatusFound {
				address = rec.Header().Get("Location")
				rec = fetch(t, srv, crawlBase+address)
			}
			if closed(path) || closed(address) {
				t.Errorf("%s (%s) is closed to crawlers: %v", path, address, disallowed)
			}
			robots := parseDOM(t, rec).with("meta", "name", "robots")
			if len(robots) != 1 || attr(robots[0], "content") != "noindex" {
				t.Errorf("%s does not ask to be left out of the index", path)
			}
		}
		for _, path := range privatePaths {
			if !slices.Contains(readable, path) && !closed(path) {
				t.Errorf("%s is open to crawlers: %v", path, disallowed)
			}
		}
		for _, path := range publicPaths {
			if closed(path) {
				t.Errorf("%s is closed to crawlers: %v", path, disallowed)
			}
		}
	})

	t.Run("sitemap.xml", func(t *testing.T) {
		var sitemap struct {
			XMLName xml.Name `xml:"http://www.sitemaps.org/schemas/sitemap/0.9 urlset"`
			URLs    []string `xml:"url>loc"`
		}
		if err := xml.Unmarshal([]byte(file(t, "/sitemap.xml", "application/xml")), &sitemap); err != nil {
			t.Fatalf("parse: %v", err)
		}
		var want []string
		for _, path := range publicPaths {
			want = append(want, crawlBase+path)
		}
		if !slices.Equal(sitemap.URLs, want) {
			t.Errorf("URLs = %v, want %v", sitemap.URLs, want)
		}
		for _, address := range sitemap.URLs {
			if rec := wantServed(t, srv, address); rec.Code != http.StatusOK {
				t.Errorf("%s = %d", address, rec.Code)
			}
		}
	})

	t.Run("llms.txt", func(t *testing.T) {
		text := file(t, "/llms.txt", "text/plain")
		addresses := regexp.MustCompile(`https://[^\s)>\]]+`).FindAllString(text, -1)
		for i, address := range addresses {
			addresses[i] = strings.TrimRight(address, ".,")
		}
		for _, want := range []string{crawlBase + "/", crawlBase + "/privacy", crawlBase + "/terms", crawlBase + "/mcp", sourceURL} {
			if !slices.Contains(addresses, want) {
				t.Errorf("no link to %s: %v", want, addresses)
			}
		}
		for _, address := range addresses {
			if private(address) {
				t.Errorf("a private page is listed: %s", address)
			}
			if strings.HasPrefix(address, crawlBase) {
				wantServed(t, srv, address)
			}
		}
		if strings.ContainsAny(text, "–—") {
			t.Error("long dash in llms.txt")
		}
	})
}
