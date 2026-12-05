package hosted

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// dom is a parsed page.
type dom struct{ root *html.Node }

func parseDOM(t *testing.T, rec *httptest.ResponseRecorder) dom {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("Content-Type = %q, want an HTML page: %s", got, rec.Body.String())
	}
	root, err := html.Parse(strings.NewReader(rec.Body.String()))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return dom{root}
}

// all returns the elements that match.
func (d dom) all(match func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	for n := range d.root.Descendants() {
		if n.Type == html.ElementNode && match(n) {
			out = append(out, n)
		}
	}
	return out
}

func (d dom) tags(name string) []*html.Node {
	return d.all(func(n *html.Node) bool { return n.Data == name })
}

// with returns the elements of one tag whose attribute has the value.
func (d dom) with(tag, key, value string) []*html.Node {
	return d.all(func(n *html.Node) bool { return n.Data == tag && attr(n, key) == value })
}

func (d dom) byID(id string) *html.Node {
	found := d.all(func(n *html.Node) bool { return attr(n, "id") == id })
	if len(found) == 0 {
		return nil
	}
	return found[0]
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == key })
}

// textOf is the text a reader gets from an element: no scripts or styles,
// and runs of white space as one space.
func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		if n.DataAtom == atom.Script || n.DataAtom == atom.Style {
			return
		}
		for c := range n.ChildNodes() {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// main is the text of the page's own content, without header and footer.
func (d dom) main(t *testing.T) string {
	t.Helper()
	found := d.tags("main")
	if len(found) != 1 {
		t.Fatalf("main elements = %d, want 1", len(found))
	}
	return textOf(found[0])
}

// form returns the form posting to action, or nil.
func (d dom) form(action string) *html.Node {
	found := d.with("form", "action", action)
	if len(found) == 0 {
		return nil
	}
	return found[0]
}

// fields are a form's named inputs and buttons.
func fields(form *html.Node) map[string][]*html.Node {
	out := map[string][]*html.Node{}
	for n := range form.Descendants() {
		if n.Type == html.ElementNode && (n.Data == "input" || n.Data == "button") && attr(n, "name") != "" {
			out[attr(n, "name")] = append(out[attr(n, "name")], n)
		}
	}
	return out
}

// links are the hrefs of the page's anchors.
func (d dom) links() []string {
	var out []string
	for _, a := range d.tags("a") {
		out = append(out, attr(a, "href"))
	}
	return out
}
