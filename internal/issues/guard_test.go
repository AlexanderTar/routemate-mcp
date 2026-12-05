package issues_test

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl/tfltest"
)

// The recorded fixtures must carry no backend key material.
func TestFixturesHoldNoKey(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate testdata directory")
	}
	offending, err := tfltest.FindKeyedFiles(filepath.Join(filepath.Dir(file), "testdata"))
	if err != nil {
		t.Fatalf("FindKeyedFiles: %v", err)
	}
	if len(offending) != 0 {
		t.Errorf("fixtures holding key material: %v", offending)
	}
}
