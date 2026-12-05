package tfl

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
)

// A caller refused by the gate does not drag down another caller who asked
// for the same thing while the refused call was in flight.
func TestRefusalStaysWithItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spent := errors.New("spent")
		release := make(chan struct{})
		backend := roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
		})
		c := New("test-key", WithHTTPClient(&http.Client{Transport: backend}),
			WithGate(func(_ context.Context, caller string) error {
				if caller == "alice" {
					<-release
					return spent
				}
				return nil
			}))

		var aliceErr, bobErr error
		var bob Response
		go func() { _, aliceErr = c.Get(WithCaller(t.Context(), "alice"), "/Line/victoria/Status") }()
		synctest.Wait()
		go func() { bob, bobErr = c.Get(WithCaller(t.Context(), "bob"), "/Line/victoria/Status") }()
		synctest.Wait()
		close(release)
		synctest.Wait()

		if !errors.Is(aliceErr, spent) {
			t.Errorf("alice = %v, want her refusal", aliceErr)
		}
		if bobErr != nil || string(bob.Body) != `{"ok":true}` {
			t.Errorf("bob = %q, %v; want the answer", bob.Body, bobErr)
		}
		if got := c.Metrics().Refusals; got != 1 {
			t.Errorf("refusals = %d, want 1", got)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
