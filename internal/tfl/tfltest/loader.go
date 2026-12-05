// Package tfltest loads scrubbed recorded backend fixtures from the
// package's testdata directory and guards that directory against key
// material. Testdata files are scrubbed copies of the research fixtures;
// refresh them with cp from the research tree, then confirm the guard
// test passes.
package tfltest

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// testdataDir resolves the package's testdata directory from the loader's
// own source location, so callers in other packages need no relative path.
func testdataDir() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("tfltest: cannot locate testdata directory")
	}
	return filepath.Join(filepath.Dir(file), "testdata")
}

// Load returns the bytes of the named testdata fixture.
func Load(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(testdataDir(), name))
	if err != nil {
		t.Fatalf("loading fixture %s: %v", name, err)
	}
	return raw
}

// FindKeyedFiles returns the paths (relative to dir) of files under dir
// holding a backend key value, walking the whole tree so fixtures in
// subdirectories are scanned too. Scrubbing is its own detector: stored
// fixtures must already be clean, so any file the scrubber changes holds a
// real-looking value. The scrubbed placeholder app_key=REDACTED is a no-op
// and passes.
func FindKeyedFiles(dir string) ([]string, error) {
	var offending []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(raw, tfl.ScrubAppKey(raw)) {
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			offending = append(offending, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return offending, nil
}
