package tfltest

import (
	"os"
	"path/filepath"
	"testing"
)

// Stored fixtures must carry no backend key values. The scrubbed placeholder
// app_key=REDACTED passes; anything else shaped like a key fails.
func TestNoAppKeyValuesInTestdata(t *testing.T) {
	offending, err := FindKeyedFiles("testdata")
	if err != nil {
		t.Fatalf("scanning testdata: %v", err)
	}
	if len(offending) > 0 {
		t.Errorf("fixtures holding a key value: %v", offending)
	}
}

// Sabotage proof for the guard: a planted real-looking key must be caught.
func TestGuardCatchesPlantedKey(t *testing.T) {
	staged := t.TempDir()
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatalf("reading testdata: %v", err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join("testdata", e.Name()))
		if err != nil {
			t.Fatalf("reading %s: %v", e.Name(), err)
		}
		if err := os.WriteFile(filepath.Join(staged, e.Name()), raw, 0o600); err != nil {
			t.Fatalf("staging %s: %v", e.Name(), err)
		}
	}
	planted := filepath.Join(staged, "crowd_live_kx.json")
	raw, err := os.ReadFile(planted)
	if err != nil {
		t.Fatalf("reading staged file: %v", err)
	}
	raw = append(raw, []byte(`,"debug":"app_key=planted-secret-9"}`)...)
	if err := os.WriteFile(planted, raw, 0o600); err != nil {
		t.Fatalf("planting key: %v", err)
	}
	plantedEscaped := filepath.Join(staged, "road_a3_status.json")
	rawEscaped, err := os.ReadFile(plantedEscaped)
	if err != nil {
		t.Fatalf("reading staged file: %v", err)
	}
	rawEscaped = append(rawEscaped, []byte(`,"debug":"{\"app_key\":\"planted-secret-9\"}"}`)...)
	if err := os.WriteFile(plantedEscaped, rawEscaped, 0o600); err != nil {
		t.Fatalf("planting escaped key: %v", err)
	}

	offending, err := FindKeyedFiles(staged)
	if err != nil {
		t.Fatalf("scanning staged dir: %v", err)
	}
	if len(offending) != 2 || offending[0] != "crowd_live_kx.json" || offending[1] != "road_a3_status.json" {
		t.Fatalf("guard found %v, want [crowd_live_kx.json road_a3_status.json]", offending)
	}
}
