package hosted

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	jsonv2 "encoding/json/v2"
)

// Client ID Metadata Documents: a client names itself by an https URL, and we
// read its registration from there. The URL is attacker-chosen, so the fetch
// reaches public addresses only, follows no redirect, and is bounded in size
// and time.
const (
	cimdMaxURL   = 2048
	cimdMaxBytes = 5 << 10
	cimdTimeout  = 5 * time.Second
	cimdCacheTTL = 5 * time.Minute
	// ponytail: the cache is dropped whole when full; evict by age if many
	// distinct clients ever connect at once.
	cimdCacheSize = 256
	// cimdUserAgent names us to the client's host, some of which refuse Go's
	// default.
	cimdUserAgent = "routemate/0.1"
)

var errBlockedAddress = errors.New("hosted: client metadata: address is not public")

// cimdState is the document fetcher and its cache. The zero value is ready;
// tests replace the transport and shorten the timeout.
type cimdState struct {
	transport http.RoundTripper
	timeout   time.Duration

	mu sync.Mutex
	// fresh holds when each stored client must be read again.
	fresh map[string]time.Time
}

// clientMetadata is what we read from a document, or from a registration
// request.
type clientMetadata struct {
	ClientID     string         `json:"client_id"`
	ClientName   string         `json:"client_name"`
	RedirectURIs []string       `json:"redirect_uris"`
	AuthMethod   string         `json:"token_endpoint_auth_method"`
	AuthMethods  []string       `json:"token_endpoint_auth_methods_supported"`
	Secret       jsontext.Value `json:"client_secret"`
}

// specialPrefixes are the ranges that are not ordinary public hosts but that
// netip does not classify. IPv6 outside 2000::/3 is refused before this list.
var specialPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		// Protocol assignments (including Teredo), documentation and 6to4.
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

var globalIPv6 = netip.MustParsePrefix("2000::/3")

// publicAddr reports whether addr is an ordinary public unicast address.
func publicAddr(addr netip.Addr) bool {
	if addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || (addr.Is6() && !globalIPv6.Contains(addr)) {
		return false
	}
	return !slices.ContainsFunc(specialPrefixes, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// publicTransport checks the address of every connection after name
// resolution, immediately before connecting, so no later DNS answer can
// swap in another one. It uses no proxy, which would dial on our behalf.
var publicTransport = &http.Transport{
	DialContext: (&net.Dialer{
		Control: func(_, address string, _ syscall.RawConn) error {
			addrPort, err := netip.ParseAddrPort(address)
			if err != nil || !publicAddr(addrPort.Addr()) {
				return errBlockedAddress
			}
			return nil
		},
	}).DialContext,
	ForceAttemptHTTP2:      true,
	DisableKeepAlives:      true,
	MaxResponseHeaderBytes: 16 << 10,
}

// validClientIDURL applies the draft's rules for a client identifier URL,
// plus the default port only so the fetch cannot probe other services.
func validClientIDURL(id string) bool {
	u, err := url.Parse(id)
	if err != nil || len(id) > cimdMaxURL || strings.Contains(id, "#") {
		return false
	}
	if u.Scheme != "https" || !validHost(u.Hostname()) || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	segments := strings.Split(u.Path, "/")
	return u.Path != "" && u.Path != "/" && !slices.Contains(segments, ".") && !slices.Contains(segments, "..")
}

// validHost requires a name in ASCII: the consent page shows it, and other
// scripts have letters that read as Latin ones. Such names arrive as xn--.
func validHost(host string) bool {
	return host != "" && !strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII })
}

// documentHost is the host that published a metadata-document client's
// registration, or empty for a client we registered ourselves.
func documentHost(clientID string) string {
	u, err := url.Parse(clientID)
	if err != nil || u.Scheme != "https" {
		return ""
	}
	return u.Host
}

// validRedirectURI accepts https, or http on this machine.
func validRedirectURI(uri string) bool {
	u, err := url.Parse(uri)
	if err != nil || len(uri) > cimdMaxURL || strings.Contains(uri, "#") || !validHost(u.Hostname()) || u.User != nil {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHost(u.Hostname()))
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

// validRedirectURIs requires a short, non-empty list with no bad entry.
func validRedirectURIs(uris []string) bool {
	return len(uris) > 0 && len(uris) <= 20 &&
		!slices.ContainsFunc(uris, func(u string) bool { return !validRedirectURI(u) })
}

// publicClient reports whether the client can use our token endpoint, which
// authenticates nobody: PKCE protects the code. A shared secret is refused.
func (m clientMetadata) publicClient() bool {
	if len(m.Secret) != 0 || strings.HasPrefix(m.AuthMethod, "client_secret_") {
		return false
	}
	return m.AuthMethod == "" || m.AuthMethod == "none" || slices.Contains(m.AuthMethods, "none")
}

// displayName bounds a client's self-chosen name for the consent page.
func displayName(name string) string {
	runes := []rune(strings.TrimSpace(name))
	return string(runes[:min(len(runes), 100)])
}

// fetchClientMetadata reads and validates the document at id.
func (s *Server) fetchClientMetadata(ctx context.Context, id string) (clientMetadata, error) {
	var doc clientMetadata
	if !validClientIDURL(id) {
		return doc, fmt.Errorf("hosted: client metadata: invalid client_id URL")
	}
	client := &http.Client{
		Transport: s.cimd.transport,
		Timeout:   cmp.Or(s.cimd.timeout, cimdTimeout),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if client.Transport == nil {
		client.Transport = publicTransport
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return doc, fmt.Errorf("hosted: client metadata: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", cimdUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return doc, fmt.Errorf("hosted: client metadata: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || err != nil ||
		(mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
		return doc, fmt.Errorf("hosted: client metadata: not a JSON document (status %d)", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, cimdMaxBytes+1))
	if err != nil {
		return doc, fmt.Errorf("hosted: client metadata: %w", err)
	}
	if len(raw) > cimdMaxBytes {
		return doc, fmt.Errorf("hosted: client metadata: document too large")
	}
	if err := jsonv2.Unmarshal(raw, &doc); err != nil {
		return doc, fmt.Errorf("hosted: client metadata: %w", err)
	}
	if doc.ClientID != id || !doc.publicClient() || !validRedirectURIs(doc.RedirectURIs) {
		return doc, fmt.Errorf("hosted: client metadata: document refused")
	}
	return doc, nil
}

// lookupClient returns the client behind a client_id. An https URL is a
// metadata document, read again once its stored copy goes stale; anything
// else must already be registered.
func (s *Server) lookupClient(ctx context.Context, id string) (Client, error) {
	if !strings.HasPrefix(id, "https://") {
		return s.store.GetClient(ctx, id)
	}
	now := s.clock()
	s.cimd.mu.Lock()
	fresh := now.Before(s.cimd.fresh[id])
	s.cimd.mu.Unlock()
	if fresh {
		return s.store.GetClient(ctx, id)
	}
	doc, err := s.fetchClientMetadata(ctx, id)
	if err != nil {
		return Client{}, err
	}
	if err := s.store.saveClient(ctx, id, displayName(doc.ClientName), doc.RedirectURIs); err != nil {
		return Client{}, err
	}
	s.cimd.mu.Lock()
	if s.cimd.fresh == nil || len(s.cimd.fresh) >= cimdCacheSize {
		s.cimd.fresh = map[string]time.Time{}
	}
	s.cimd.fresh[id] = now.Add(cimdCacheTTL)
	s.cimd.mu.Unlock()
	return s.store.GetClient(ctx, id)
}

// saveClient inserts a client, or replaces the name and redirects of one
// already stored under the same id.
func (s *Store) saveClient(ctx context.Context, id, name string, redirectURIs []string) error {
	raw, err := jsonv2.Marshal(redirectURIs)
	if err != nil {
		return fmt.Errorf("hosted: save client: %w", err)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO oauth_clients (client_id, name, redirect_uris, created_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (client_id) DO UPDATE SET name = excluded.name, redirect_uris = excluded.redirect_uris`,
		id, name, string(raw), s.now().UTC().Format(sortableTime))
	if err != nil {
		return fmt.Errorf("hosted: save client: %w", err)
	}
	return nil
}
