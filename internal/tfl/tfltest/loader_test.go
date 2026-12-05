package tfltest

import (
	"encoding/json"
	"testing"
)

// The loader hands recorded fixtures to tests from the package's testdata.
func TestLoadReadsFixture(t *testing.T) {
	raw := Load(t, "line_tube_disruption.json")
	if len(raw) == 0 {
		t.Fatalf("Load returned an empty fixture")
	}
	if !json.Valid(raw) {
		t.Fatalf("Load returned %d bytes that are not valid JSON", len(raw))
	}
}
