package plan

import (
	"bytes"
	"compress/flate"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
)

// RouteToken is a signed, versioned encoding of a planned query and its
// legs, so check_route can re-check it. Only a short id for it rides on
// every condensed option; the legs stay server-side in a TokenStore. The
// store drops the query endpoints on Mint, keeping only the legs.
type RouteToken struct {
	Version int        `json:"v"`
	From    string     `json:"f"`
	To      string     `json:"t"`
	Depart  time.Time  `json:"d"`
	Arrive  time.Time  `json:"a"`
	Created time.Time  `json:"c"`
	Legs    []TokenLeg `json:"l"`
}

// TokenLeg is one leg inside a route token: the join keys, the planned
// times, and the issue keys seen at plan time for new-vs-ongoing
// comparison.
type TokenLeg struct {
	Mode      string       `json:"m"`
	Line      string       `json:"l,omitempty"`
	Direction string       `json:"d,omitempty"`
	From      string       `json:"f,omitempty"`
	To        string       `json:"t,omitempty"`
	Stops     []string     `json:"s,omitempty"`
	Start     time.Time    `json:"b"`
	End       time.Time    `json:"e"`
	Issues    []TokenIssue `json:"i,omitempty"`
}

// TokenIssue is one plan-time issue reduced to what check_route matches
// fresh issues on. Text and validity move between fetches; these do not.
type TokenIssue struct {
	Kind  issues.Kind `json:"k"`
	Line  string      `json:"l,omitempty"`
	Place string      `json:"p,omitempty"`
}

// tokenVersion is the only token struct this build writes. Version 1
// carried whole issues; older tokens are rejected and the caller passes
// explicit legs instead.
const tokenVersion = 2

// tokenPrefix marks the short-id form; v2Prefix marks the previous
// stateless form, still read back so tokens minted before the switch keep
// working.
const tokenPrefix = "v3"

const v2Prefix = "v2"

// tokenTTL bounds a minted id: a route stays checkable for two hours
// after minting, then the caller plans again.
const tokenTTL = 2 * time.Hour

// tokenKeyEnv carries the signing key on hosted deployments.
const tokenKeyEnv = "ROUTEMATE_TOKEN_KEY"

// minTokenKeyBytes is the shortest signing key accepted.
const minTokenKeyBytes = 32

// issueKeys reduces issues to their token keys.
func issueKeys(found []issues.Issue) []TokenIssue {
	var out []TokenIssue
	for _, issue := range found {
		key := TokenIssue{Kind: issue.Kind, Line: issue.Line, Place: issue.Place}
		if !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out
}

// NewRouteToken snapshots a planned option into a token.
func NewRouteToken(from, to string, option Option, now time.Time) RouteToken {
	token := RouteToken{
		Version: tokenVersion,
		From:    from,
		To:      to,
		Depart:  option.Depart,
		Arrive:  option.Arrive,
		Created: now,
		Legs:    make([]TokenLeg, 0, len(option.Legs)),
	}
	for _, leg := range option.Legs {
		token.Legs = append(token.Legs, TokenLeg{
			Mode:      leg.Mode,
			Line:      leg.Line,
			Direction: leg.Direction,
			From:      leg.From,
			To:        leg.To,
			Stops:     leg.Stops,
			Start:     leg.Start,
			End:       leg.End,
			Issues:    issueKeys(leg.Issues),
		})
	}
	return token
}

// storedToken is one minted route with its expiry and the caller it was
// minted for, so eviction stays within the caller's own ids.
type storedToken struct {
	Token   RouteToken `json:"token"`
	Expires time.Time  `json:"expires"`
	Caller  string     `json:"caller"`
}

// TokenStore mints the short route ids that ride on condensed options and
// reads them back for check_route. Ids are random and signed, entries
// live only in server memory and expire two hours after minting; a
// restart loses them and the caller plans again.
type TokenStore struct {
	key []byte
	mu  sync.Mutex
	ids map[string]storedToken
}

// maxTokensPerCaller bounds one caller's ids: beyond it minting drops her
// own earliest-expiring ids, never another caller's. The hosted budget
// allows a caller 60 upstream calls a minute and 1000 a day, and a plan
// mints at most a handful of ids, so 500 covers a heavy two-hour window
// with headroom while keeping one caller from pushing out the rest.
const maxTokensPerCaller = 500

// maxHostedCallers sizes the shared pool: the global cap is the per-caller
// cap times the hosted callers expected in a two-hour window. Past that
// many distinct callers the earliest-expiring id across the pool may go,
// which the unknown-id error already covers by saying an id can go early
// and to plan again.
const maxHostedCallers = 100

// maxStoredTokens bounds the memory growth: the per-caller cap times the
// expected hosted callers. Two hours of planning stay far below it.
const maxStoredTokens = maxTokensPerCaller * maxHostedCallers

// NewTokenStore returns the store signing with key.
func NewTokenStore(key []byte) *TokenStore {
	return &TokenStore{key: key, ids: map[string]storedToken{}}
}

// Mint registers token and returns its short id form: version, random id
// and signature. The query endpoints are dropped before storing: they can
// be postcodes or coordinates, nothing reads them back, and the stored
// route is only line, stop and time legs. Entries expire two hours after
// minting on the caller's clock.
func (s *TokenStore) Mint(token RouteToken, now time.Time) string {
	return s.MintFor("", token, now)
}

// MintFor registers token for caller and returns its short id form.
// Eviction stays within the caller's own ids while the shared pool has
// room: one caller minting past her cap drops her own earliest-expiring
// ids. Past the global bound the largest caller loses her earliest ids
// first, so one busy caller does not push out another's; only many distinct
// callers may drop the global earliest, which the unknown-id error covers.
func (s *TokenStore) MintFor(caller string, token RouteToken, now time.Time) string {
	token.From, token.To = "", ""
	raw := make([]byte, 9)
	_, _ = rand.Read(raw) // never fails
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now, caller)
	for countCaller(s.ids, caller) >= maxTokensPerCaller {
		evictEarliestForCaller(s.ids, caller)
	}
	for {
		id := base64.RawURLEncoding.EncodeToString(raw)
		if _, taken := s.ids[id]; !taken {
			s.ids[id] = storedToken{Token: token, Expires: now.Add(tokenTTL), Caller: caller}
			s.pruneLocked(now, caller)
			return tokenPrefix + "." + id + "." + base64.RawURLEncoding.EncodeToString(signToken(s.key, id))
		}
		_, _ = rand.Read(raw) // never fails
	}
}

// Lookup reads back a minted id, or a token in the previous stateless
// form. Unknown, expired and tampered ids fail, pointing the caller at
// explicit legs.
func (s *TokenStore) Lookup(signed string, now time.Time) (RouteToken, error) {
	parts := strings.Split(signed, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return RouteToken{}, fmt.Errorf("plan: route token: want version.payload.signature")
	}
	switch parts[0] {
	case tokenPrefix:
		return s.lookupID(parts[1], parts[2], now)
	case v2Prefix:
		return decodeV2(parts[1], parts[2], s.key)
	default:
		return RouteToken{}, fmt.Errorf("plan: route token version %q is not supported (want %s): pass explicit legs instead", parts[0], tokenPrefix)
	}
}

// lookupID verifies a short id and returns its route.
func (s *TokenStore) lookupID(id, sig string, now time.Time) (RouteToken, error) {
	raw, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return RouteToken{}, fmt.Errorf("plan: route token signature: %w", err)
	}
	if !hmac.Equal(signToken(s.key, id), raw) {
		return RouteToken{}, fmt.Errorf("plan: route token signature does not match")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.ids[id]
	if !ok {
		return RouteToken{}, fmt.Errorf("plan: route token is unknown or expired (ids last 2 hours and can go early when the store is full): plan it again with plan_journey or pass the route as legs")
	}
	if !now.Before(entry.Expires) {
		delete(s.ids, id)
		return RouteToken{}, fmt.Errorf("plan: route token is unknown or expired (ids last 2 hours and can go early when the store is full): plan it again with plan_journey or pass the route as legs")
	}
	return entry.Token, nil
}

// signToken is the HMAC over the version and id, truncated to 128 bits.
func signToken(key []byte, id string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(tokenPrefix + "." + id))
	return mac.Sum(nil)[:16]
}

// pruneLocked drops expired ids and, past the size bound, the
// earliest-expiring ones. While the pool is over the global bound it drops
// the largest caller's earliest ids first, so one busy caller does not push
// out another's; only a pool of many distinct callers falls back to the
// global earliest across callers.
func (s *TokenStore) pruneLocked(now time.Time, _ string) {
	for id, entry := range s.ids {
		if !now.Before(entry.Expires) {
			delete(s.ids, id)
		}
	}
	for len(s.ids) > maxStoredTokens {
		evictLargestCaller(s.ids)
	}
}

// countCaller counts the caller's live ids.
func countCaller(ids map[string]storedToken, caller string) int {
	n := 0
	for _, entry := range ids {
		if entry.Caller == caller {
			n++
		}
	}
	return n
}

// evictEarliestForCaller drops the caller's earliest-expiring id, so a
// caller past her cap loses her own ids, never another caller's.
func evictEarliestForCaller(ids map[string]storedToken, caller string) {
	var oldest string
	var oldestExp time.Time
	first := true
	for id, entry := range ids {
		if entry.Caller != caller {
			continue
		}
		if first || entry.Expires.Before(oldestExp) {
			oldest, oldestExp, first = id, entry.Expires, false
		}
	}
	if !first {
		delete(ids, oldest)
	}
}

// evictLargestCaller drops the largest caller's earliest-expiring id, so a
// busy caller filling the shared pool loses her own ids before another
// caller's earliest goes.
func evictLargestCaller(ids map[string]storedToken) {
	counts := map[string]int{}
	for _, entry := range ids {
		counts[entry.Caller]++
	}
	largest := ""
	for caller, n := range counts {
		if largest == "" || n > counts[largest] {
			largest = caller
		}
	}
	if largest != "" {
		evictEarliestForCaller(ids, largest)
		return
	}
	evictEarliestExpiring(ids)
}

// evictEarliestExpiring drops ids past the size bound, earliest expiry
// first. Pruning calls it after dropping expired ids, so the bound and
// the expiry share one helper.
func evictEarliestExpiring(ids map[string]storedToken) {
	for len(ids) > maxStoredTokens {
		var oldest string
		var oldestExp time.Time
		first := true
		for id, entry := range ids {
			if first || entry.Expires.Before(oldestExp) {
				oldest, oldestExp, first = id, entry.Expires, false
			}
		}
		delete(ids, oldest)
	}
}

// decodeV2 reads back the previous stateless form: version, compressed
// payload and signature. The signature is checked before anything is
// decompressed.
func decodeV2(payload, sig string, key []byte) (RouteToken, error) {
	raw, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return RouteToken{}, fmt.Errorf("plan: route token signature: %w", err)
	}
	if !hmac.Equal(signV2(v2Prefix+"."+payload, key), raw) {
		return RouteToken{}, fmt.Errorf("plan: route token signature does not match")
	}
	packed, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return RouteToken{}, fmt.Errorf("plan: route token payload: %w", err)
	}
	body, err := io.ReadAll(flate.NewReader(bytes.NewReader(packed)))
	if err != nil {
		return RouteToken{}, fmt.Errorf("plan: route token payload: %w", err)
	}
	var token RouteToken
	if err := json.Unmarshal(body, &token); err != nil {
		return RouteToken{}, fmt.Errorf("plan: route token payload: %w", err)
	}
	if token.Version != tokenVersion {
		return RouteToken{}, fmt.Errorf("plan: route token version %d is not supported (want %d): pass explicit legs instead", token.Version, tokenVersion)
	}
	return token, nil
}

// signV2 is the HMAC over the version and payload.
func signV2(signed string, key []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(signed))
	return mac.Sum(nil)
}

// TokenKey returns the route-token signing key: the environment on
// hosted deployments, otherwise a random key created once in the user
// config dir.
func TokenKey() ([]byte, error) {
	if env := os.Getenv(tokenKeyEnv); env != "" {
		return checkKey([]byte(env), tokenKeyEnv)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("plan: token key: %w", err)
	}
	path := filepath.Join(dir, "routemate", "route.key")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err = createKey(path); err == nil {
			raw, err = os.ReadFile(path)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("plan: token key: %w", err)
	}
	return checkKey(raw, path)
}

// checkKey refuses keys too short to sign with, naming where the key
// came from and never the key itself.
func checkKey(key []byte, source string) ([]byte, error) {
	if len(key) < minTokenKeyBytes {
		return nil, fmt.Errorf("plan: token key: %s holds %d bytes, want at least %d", source, len(key), minTokenKeyBytes)
	}
	return key, nil
}

// createKey writes a fresh random key at path unless one is there. The
// key is written in full to an exclusive temp file (mode 600) and then
// linked into place: linking fails if the path exists, so racing first
// runs agree on one key and none reads a half-written file.
func createKey(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "route.key-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	key := make([]byte, minTokenKeyBytes)
	_, _ = rand.Read(key) // never fails
	_, err = tmp.Write(key)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}
