package mcpserver

import (
	"testing"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl/tfltest"
)

// The recorded fixtures must carry no backend key material.
func TestFixturesHoldNoKey(t *testing.T) {
	offending, err := tfltest.FindKeyedFiles("testdata")
	if err != nil {
		t.Fatalf("FindKeyedFiles: %v", err)
	}
	if len(offending) != 0 {
		t.Errorf("fixtures holding key material: %v", offending)
	}
}
