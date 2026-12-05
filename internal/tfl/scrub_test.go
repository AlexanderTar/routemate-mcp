package tfl

import (
	"encoding/json"
	"strings"
	"testing"
)

// Escaped echo shapes must scrub to valid JSON: the value match must stop
// before the escape backslash so the closing \" stays intact.
func TestScrubKeepsEscapedJSONValid(t *testing.T) {
	in := []byte(`{"s":"{\"app_key\":\"abc123\"}"}`)
	out := ScrubAppKey(in)
	if strings.Contains(string(out), "abc123") {
		t.Fatalf("scrubbed body still holds the value: %q", out)
	}
	if !strings.Contains(string(out), `REDACTED`) {
		t.Fatalf("scrubbed body = %q, want the REDACTED placeholder", out)
	}
	if !json.Valid(out) {
		t.Fatalf("scrubbed body is not valid JSON: %q", out)
	}
}

// The scrubbed escaped placeholder is already clean: the guard must not
// flag it as keyed.
func TestScrubLeavesEscapedRedactedAlone(t *testing.T) {
	in := []byte(`{"s":"{\"app_key\":\"REDACTED\"}"}`)
	if out := ScrubAppKey(in); string(out) != string(in) {
		t.Fatalf("scrub changed the escaped placeholder: %q -> %q", in, out)
	}
}
