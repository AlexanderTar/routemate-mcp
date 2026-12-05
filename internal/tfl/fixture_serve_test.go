package tfl_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl/tfltest"
)

// A recorded fixture served by the fake backend comes back scrubbed,
// proving the loader output flows through the client untouched otherwise.
func TestGetServesRecordedFixture(t *testing.T) {
	raw := tfltest.Load(t, "arr_line_northern_kx.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)

	c := tfl.New("test-key", tfl.WithBaseURL(srv.URL))
	resp, err := c.Get(t.Context(), "/Line/northern/Arrivals/940GZZLUKSX")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(resp.Body) == 0 {
		t.Fatalf("Get returned an empty body for a %d-byte fixture", len(raw))
	}
	if want := tfl.ScrubAppKey(raw); !bytes.Equal(resp.Body, want) {
		t.Fatalf("Get returned %d bytes, want the %d-byte scrubbed fixture", len(resp.Body), len(want))
	}
}

// A 300 disambiguation answer surfaces as a StatusError carrying the scrubbed
// body, so place resolution can pick from the candidates instead of losing
// them to a bare status error.
func TestGetSurfacesDisambiguationBody(t *testing.T) {
	raw := tfltest.Load(t, "journey_300_freetext.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultipleChoices)
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)

	c := tfl.New("test-key", tfl.WithBaseURL(srv.URL))
	_, err := c.Get(t.Context(), "/Journey/JourneyResults/Brixton/to/940GZZLUKSX")
	if err == nil {
		t.Fatalf("Get(300) = nil error, want a StatusError carrying the body")
	}
	statusErr, ok := errors.AsType[*tfl.StatusError](err)
	if !ok {
		t.Fatalf("Get(300) error = %T, want *tfl.StatusError", err)
	}
	if statusErr.Status != http.StatusMultipleChoices {
		t.Errorf("StatusError.Status = %d, want 300", statusErr.Status)
	}
	if want := tfl.ScrubAppKey(raw); !bytes.Equal(statusErr.Body, want) {
		t.Errorf("StatusError carries %d bytes, want the %d-byte scrubbed body", len(statusErr.Body), len(want))
	}
}
