package plan

import (
	"bytes"
	"compress/flate"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	json "encoding/json/v2"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
)

func testRouteToken(t *testing.T) RouteToken {
	t.Helper()
	now := time.Date(2026, time.December, 3, 15, 0, 0, 0, time.UTC)
	return NewRouteToken("940GZZLUKSX", "940GZZLUCYF", Option{
		Depart: now.Add(30 * time.Minute),
		Arrive: now.Add(54 * time.Minute),
		Legs: []Leg{
			{
				Mode: "tube", Line: "northern", Direction: "Southbound",
				From: "940GZZLUKSX", To: "940GZZLULNB",
				Stops: []string{"940GZZLUKSX", "940GZZLUAST", "940GZZLULNB"},
				Start: now.Add(30 * time.Minute), End: now.Add(40 * time.Minute),
			},
		},
	}, now)
}

func testTokenStore() *TokenStore {
	return NewTokenStore([]byte("test-key-with-enough-entropy-123456"))
}

func testFixedNow() time.Time {
	return time.Date(2026, time.December, 3, 15, 0, 0, 0, time.UTC)
}

func TestRouteTokenRoundTrip(t *testing.T) {
	store := testTokenStore()
	now := testFixedNow()
	token := store.Mint(testRouteToken(t), now)
	if token == "" || strings.Count(token, ".") != 2 {
		t.Fatalf("Mint = %q, want version.id.signature", token)
	}
	got, err := store.Lookup(token, now)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if got.From != "" || got.To != "" || len(got.Legs) != 1 {
		t.Errorf("Lookup = %+v, want the endpoints dropped and the legs kept", got)
	}
	if got.Legs[0].Line != "northern" || len(got.Legs[0].Stops) != 3 {
		t.Errorf("decoded leg = %+v, want line and stops", got.Legs[0])
	}
}

// flipFirst changes the first character to a different base64url character,
// so the tamper always changes the value: writing a fixed "A" is a no-op
// when the random id or signature already starts with "A".
func flipFirst(s string) string {
	if s == "" {
		return s
	}
	if s[0] != 'A' {
		return "A" + s[1:]
	}
	return "B" + s[1:]
}

func TestRouteTokenTamperRejected(t *testing.T) {
	store := testTokenStore()
	now := testFixedNow()
	token := store.Mint(testRouteToken(t), now)
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != "v3" || parts[1] == "" || parts[2] == "" {
		t.Fatalf("Mint = %q, want v3.id.signature", token)
	}
	if tampered := flipFirst(parts[1]); tampered == parts[1] {
		t.Fatalf("flipFirst(%q) did not change the id, the tamper would be a no-op", parts[1])
	}
	if tampered := flipFirst(parts[2]); tampered == parts[2] {
		t.Fatalf("flipFirst(%q) did not change the signature, the tamper would be a no-op", parts[2])
	}
	if _, err := store.Lookup(parts[0]+"."+flipFirst(parts[1])+"."+parts[2], now); err == nil {
		t.Errorf("Lookup accepted a tampered id, want an error")
	}
	wrongKey := NewTokenStore([]byte("a-different-test-key-1234567890"))
	if _, err := wrongKey.Lookup(token, now); err == nil {
		t.Errorf("Lookup accepted a wrong key, want an error")
	}
	sigCut := parts[0] + "." + parts[1] + "." + flipFirst(parts[2])
	if _, err := store.Lookup(sigCut, now); err == nil {
		t.Errorf("Lookup accepted a tampered signature, want an error")
	}
	if _, err := store.Lookup("v9."+parts[1]+"."+parts[2], now); err == nil {
		t.Errorf("Lookup accepted version 9, want an unsupported-version error")
	}
	if _, err := store.Lookup("not-a-token", now); err == nil {
		t.Errorf("Lookup accepted garbage, want an error")
	}
}

// Minted ids stay usable for two hours, then fail, pointing the caller
// at explicit legs.
func TestRouteTokenExpires(t *testing.T) {
	store := testTokenStore()
	now := testFixedNow()
	token := store.Mint(testRouteToken(t), now)
	if _, err := store.Lookup(token, now.Add(115*time.Minute)); err != nil {
		t.Errorf("Lookup before two hours: %v, want the route", err)
	}
	if _, err := store.Lookup(token, now.Add(121*time.Minute)); err == nil {
		t.Errorf("Lookup accepted a token past two hours, want an error")
	} else if !strings.Contains(err.Error(), "expired") {
		t.Errorf("error = %q, want it to say the token expired", err)
	}
}

// Ids live only in memory: a new store with the same key knows nothing,
// so a restart loses them and the caller plans again.
func TestRouteTokenLostOnRestart(t *testing.T) {
	now := testFixedNow()
	first := testTokenStore()
	token := first.Mint(testRouteToken(t), now)
	second := testTokenStore()
	if _, err := second.Lookup(token, now); err == nil {
		t.Errorf("Lookup in a new store accepted the old id, want an unknown-id error")
	} else if !strings.Contains(err.Error(), "unknown or expired") {
		t.Errorf("error = %q, want it to say the token is unknown or expired", err)
	}
}

func TestRouteTokenKeySource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("HOME", home)
	t.Setenv("ROUTEMATE_TOKEN_KEY", "")

	first, err := TokenKey()
	if err != nil {
		t.Fatalf("TokenKey: %v", err)
	}
	if len(first) < 32 {
		t.Errorf("TokenKey = %d bytes, want at least 32", len(first))
	}
	second, err := TokenKey()
	if err != nil {
		t.Fatalf("TokenKey: %v", err)
	}
	if string(first) != string(second) {
		t.Errorf("TokenKey created a new key on second run, want the stored one reused")
	}
	var keyPath string
	_ = filepath.Walk(home, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			keyPath = path
		}
		return nil
	})
	if keyPath == "" {
		t.Fatalf("TokenKey stored no key file")
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("key file mode = %o, want 600", info.Mode().Perm())
	}

	t.Setenv("ROUTEMATE_TOKEN_KEY", "hosted-key-from-env-with-32-bytes!!")
	envKey, err := TokenKey()
	if err != nil {
		t.Fatalf("TokenKey from env: %v", err)
	}
	if string(envKey) != "hosted-key-from-env-with-32-bytes!!" {
		t.Errorf("TokenKey ignored the environment")
	}
}

// The token rides on every option, so backend text must not change its
// size: a short id names the route either way.
func TestRouteTokenIgnoresIssueText(t *testing.T) {
	store := testTokenStore()
	now := testFixedNow()
	mint := func(text string) string {
		t.Helper()
		return store.Mint(NewRouteToken("A", "B", Option{Legs: []Leg{{
			Mode: "tube", Line: "northern", From: "A", To: "B", Start: now, End: now,
			Issues: []issues.Issue{{
				Severity: issues.SeverityMinor, Kind: issues.KindLineStatus,
				Text: text, Line: "northern", Place: "X",
			}},
		}}}, now), now)
	}
	short, long := mint(""), mint(strings.Repeat("minor delays due to an earlier fault. ", 20))
	if len(short) != len(long) {
		t.Errorf("token is %d characters with issue text and %d without, want backend text left out", len(long), len(short))
	}
	got, err := store.Lookup(long, now)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	kept := got.Legs[0].Issues
	if len(kept) != 1 || kept[0].Kind != issues.KindLineStatus || kept[0].Line != "northern" || kept[0].Place != "X" {
		t.Errorf("issue keys = %+v, want kind, line and place", kept)
	}
}

// largeRouteToken builds the kind of token a long multi-leg option carries:
// six legs with their stops and issue keys.
func largeRouteToken() RouteToken {
	now := time.Date(2026, time.December, 3, 15, 0, 0, 0, time.UTC)
	legs := []Leg{}
	for _, line := range []struct {
		mode, id string
		stops    int
	}{
		{"tube", "northern", 8}, {"bus", "70", 12}, {"tube", "piccadilly", 10},
		{"overground", "windrush", 9}, {"bus", "110", 14}, {"tube", "central", 11},
	} {
		stops := make([]string, line.stops)
		for i := range stops {
			stops[i] = "940GZZLU" + string(rune('0'+(i/100)%10)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10)) + "0"
		}
		legs = append(legs, Leg{
			Mode: line.mode, Line: line.id, Direction: "Inbound",
			From: "940GZZLUKSX", To: "940GZZLUCYF",
			Stops: stops, Start: now, End: now.Add(20 * time.Minute),
			Issues: []issues.Issue{{
				Severity: issues.SeverityMinor, Kind: issues.KindLineStatus,
				Line: line.id, Place: "940GZZLUKSX-940GZZLUCYF",
			}},
		})
	}
	return NewRouteToken("940GZZLUKSX", "940GZZLUCYF", Option{
		Depart: now, Arrive: now.Add(time.Hour), Legs: legs,
	}, now)
}

// Route tokens ride on every option and models miscopy them around 430 to
// 540 characters, so a token must stay short enough to copy and still
// round-trip.
func TestRouteTokenStaysShort(t *testing.T) {
	store := testTokenStore()
	now := testFixedNow()
	token := store.Mint(largeRouteToken(), now)
	if len(token) > 64 {
		t.Errorf("token is %d characters, want at most 64 to copy reliably", len(token))
	}
	got, err := store.Lookup(token, now)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	want := largeRouteToken()
	if len(got.Legs) != len(want.Legs) {
		t.Fatalf("Lookup kept %d legs, want %d", len(got.Legs), len(want.Legs))
	}
	for i, leg := range got.Legs {
		if leg.Line != want.Legs[i].Line || !slices.Equal(leg.Stops, want.Legs[i].Stops) {
			t.Errorf("leg %d = %+v, want line and stops of %+v", i, leg, want.Legs[i])
		}
		if !leg.Start.Equal(want.Legs[i].Start) || !leg.End.Equal(want.Legs[i].End) {
			t.Errorf("leg %d times = %v to %v, want %v to %v", i, leg.Start, leg.End, want.Legs[i].Start, want.Legs[i].End)
		}
	}
}

// A version 1 token, minted by the first format with the same key.
const v1Token = "v1.eyJWZXJzaW9uIjoxLCJGcm9tIjoiQSIsIlRvIjoiQiIsIkRlcGFydCI6IjAwMDEtMDEtMDFUMDA6MDA6MDBaIiwiQXJyaXZlIjoiMDAwMS0wMS0wMVQwMDowMDowMFoiLCJDcmVhdGVkIjoiMDAwMS0wMS0wMVQwMDowMDowMFoiLCJMZWdzIjpbeyJNb2RlIjoidHViZSIsIkxpbmUiOiJub3J0aGVybiIsIkRpcmVjdGlvbiI6IiIsIkZyb20iOiJBIiwiVG8iOiJCIiwiU3RvcHMiOltdLCJTdGFydCI6IjIwMjYtMTItMDNUMTU6MDA6MDBaIiwiRW5kIjoiMjAyNi0xMi0wM1QxNTowMDowMFoiLCJJc3N1ZXMiOltdfV19.gzmsK81tyN0_AIqgGTBMZhfGe6g-9luSPtXv4ljHJe4"

func TestRouteTokenOldVersionRejected(t *testing.T) {
	store := testTokenStore()
	_, err := store.Lookup(v1Token, testFixedNow())
	if err == nil {
		t.Fatalf("Lookup accepted a version 1 token, want it rejected")
	}
	// The caller's way out is part of the contract: check_route also
	// takes explicit legs.
	if !strings.Contains(err.Error(), "legs") {
		t.Errorf("error = %q, want it to point at explicit legs", err)
	}
}

// mintV2 encodes a token in the previous stateless form: version,
// compressed payload and signature. Ids replaced the form, but tokens
// minted before the switch keep working.
func mintV2(t *testing.T, token RouteToken, key []byte) string {
	t.Helper()
	token.Version = tokenVersion
	raw, err := json.Marshal(token)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var packed bytes.Buffer
	w, err := flate.NewWriter(&packed, flate.BestCompression)
	if err != nil {
		t.Fatalf("flate: %v", err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatalf("flate write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("flate close: %v", err)
	}
	signed := v2Prefix + "." + base64.RawURLEncoding.EncodeToString(packed.Bytes())
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(signed))
	return signed + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestRouteTokenOldFormStillReads(t *testing.T) {
	store := testTokenStore()
	v2 := mintV2(t, testRouteToken(t), []byte("test-key-with-enough-entropy-123456"))
	got, err := store.Lookup(v2, time.Date(2026, time.December, 3, 16, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Lookup of a version 2 token: %v", err)
	}
	if len(got.Legs) != 1 || got.Legs[0].Line != "northern" {
		t.Errorf("Lookup of a version 2 token = %+v, want its legs", got)
	}
}

// keyFile points the user config dir at a temp home and returns where the
// local key lives.
func keyFile(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("ROUTEMATE_TOKEN_KEY", "")
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("UserConfigDir: %v", err)
	}
	return filepath.Join(dir, "routemate", "route.key")
}

func TestRouteTokenKeyRejectsShortKeys(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		file      []byte
	}{
		{name: "short env key", env: "short"},
		{name: "empty key file", file: []byte{}},
		{name: "truncated key file", file: make([]byte, 31)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := keyFile(t)
			t.Setenv("ROUTEMATE_TOKEN_KEY", tc.env)
			if tc.file != nil {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if err := os.WriteFile(path, tc.file, 0o600); err != nil {
					t.Fatalf("write key: %v", err)
				}
			}
			if key, err := TokenKey(); err == nil {
				t.Errorf("TokenKey returned a %d-byte key, want an error", len(key))
			}
		})
	}
}

// Minting past the bound drops the earliest-expiring ids so memory
// stays bounded on the hosted service.
func TestTokenStoreBoundsEntries(t *testing.T) {
	store := testTokenStore()
	now := testFixedNow()
	for range maxStoredTokens + 10 {
		store.Mint(testRouteToken(t), now)
	}
	store.mu.Lock()
	n := len(store.ids)
	store.mu.Unlock()
	if n > maxStoredTokens {
		t.Errorf("store holds %d ids, want at most %d", n, maxStoredTokens)
	}
}

// One caller cannot evict another's ids: the pool is bounded per caller,
// so a busy caller minting past her own cap drops her own earliest ids
// while the other caller's ids survive. Flooding past the shared pool
// still keeps another caller's earliest ids: the global bound first drops
// the minting caller's own ids.
func TestTokenStoreIsolatesCallers(t *testing.T) {
	store := testTokenStore()
	now := testFixedNow()
	bob := store.MintFor("bob", testRouteToken(t), now)
	var alice []string
	for range maxTokensPerCaller + 10 {
		alice = append(alice, store.MintFor("alice", testRouteToken(t), now))
	}
	if _, err := store.Lookup(bob, now); err != nil {
		t.Errorf("Lookup of bob's id after alice flooded the pool: %v, want the route", err)
	}
	if _, err := store.Lookup(alice[len(alice)-1], now); err != nil {
		t.Errorf("Lookup of alice's newest id: %v, want the route", err)
	}
	store.mu.Lock()
	n := len(store.ids)
	store.mu.Unlock()
	if want := maxTokensPerCaller + 1; n != want {
		t.Errorf("store holds %d ids, want alice capped at %d plus bob's", n, maxTokensPerCaller)
	}

	// Fill the shared pool past its global bound with direct inserts, bob
	// earliest, then mint for a new caller: bob must survive because the
	// global bound drops the minter's own ids first.
	full := testTokenStore()
	now = testFixedNow()
	bobFull := full.MintFor("bob", testRouteToken(t), now)
	bobID := bobFull
	if parts := strings.Split(bobFull, "."); len(parts) == 3 {
		bobID = parts[1]
	}
	full.mu.Lock()
	if entry, ok := full.ids[bobID]; ok {
		entry.Expires = now.Add(time.Hour)
		full.ids[bobID] = entry
	}
	for i := 0; i < maxStoredTokens-1; i++ {
		full.ids["flood"+string(rune('0'+i%10))+string(rune('0'+(i/10)%10))+string(rune('0'+(i/100)%10))+string(rune('0'+(i/1000)%10))+string(rune('0'+(i/10000)%10))+string(rune('0'+(i/100000)%10))] = storedToken{
			Token:   testRouteToken(t),
			Expires: now.Add(tokenTTL + time.Duration(i+1)*time.Second),
			Caller:  "flood",
		}
	}
	full.mu.Unlock()
	aliceFull := full.MintFor("alice", testRouteToken(t), now)
	if _, err := full.Lookup(bobFull, now); err != nil {
		t.Errorf("Lookup of bob's id after the shared pool filled: %v, want the route", err)
	}
	if _, err := full.Lookup(aliceFull, now); err != nil {
		t.Errorf("Lookup of alice's newest id after the shared pool filled: %v, want the route", err)
	}
}

func TestRouteTokenKeyConcurrentFirstRun(t *testing.T) {
	for range 20 {
		keyFile(t)
		keys := make([]string, 16)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range keys {
			wg.Go(func() {
				<-start
				key, err := TokenKey()
				if err != nil {
					t.Errorf("TokenKey: %v", err)
				}
				keys[i] = string(key)
			})
		}
		close(start)
		wg.Wait()
		if distinct := len(slices.Compact(slices.Sorted(slices.Values(keys)))); distinct != 1 {
			t.Fatalf("concurrent first runs got %d different keys, want 1", distinct)
		}
	}
}
