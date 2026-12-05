package tfl

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// The key travels only as the app_key request header. It must never appear
// in the request URL, and any app_key value echoed back in a response body
// must be scrubbed before the body is returned, whatever its shape.
func TestAppKeyHeaderOnly(t *testing.T) {
	const key = "test-key-abc123"
	cases := []struct {
		name string
		echo string
	}{
		{"query pair", `{"echo":"app_key=test-key-abc123"}`},
		{"json member", `{"app_key":"test-key-abc123"}`},
		{"header dump", `{"header":"app_key: test-key-abc123"}`},
		{"json escaped", `{"s":"{\"app_key\":\"test-key-abc123\"}"}`},
		{"url encoded equals", `{"link":"x?app_key%3Dtest-key-abc123"}`},
		{"url encoded colon", `{"header":"app_key%3Atest-key-abc123"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotHeader, gotRawQuery string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotHeader = r.Header.Get("app_key")
				gotRawQuery = r.URL.RawQuery
				// The backend refuses Go's default user agent.
				if strings.HasPrefix(r.UserAgent(), "Go-http-client") {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.echo))
			}))
			t.Cleanup(srv.Close)

			c := New(key, WithBaseURL(srv.URL))
			resp, err := c.Get(t.Context(), "/Line/mode/tube/Status")
			if err != nil {
				t.Fatalf("Get returned an error: %v", err)
			}

			if gotHeader != key {
				t.Errorf("app_key header = %q, want %q", gotHeader, key)
			}
			if strings.Contains(gotRawQuery, key) || strings.Contains(gotRawQuery, "app_key") {
				t.Errorf("request URL query = %q, must not carry the key", gotRawQuery)
			}
			if strings.Contains(string(resp.Body), key) {
				t.Errorf("response body still contains the key: %q", resp.Body)
			}
			if !strings.Contains(string(resp.Body), "REDACTED") {
				t.Errorf("response body = %q, want scrubbed placeholder", resp.Body)
			}
			if !json.Valid(resp.Body) {
				t.Errorf("scrubbed body is not valid JSON: %q", resp.Body)
			}
		})
	}
}

// Cancelling one caller mid-flight must not fail the others merged onto the
// same upstream call: the shared fetch runs detached from any one caller,
// and the upstream call is counted against the caller that started it.
func TestCancelledCallerDoesNotFailMergedWaiters(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)

	c := New("test-key", WithBaseURL(srv.URL))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const path = "/Line/victoria/Status"
	type outcome struct {
		resp Response
		err  error
	}
	firstDone := make(chan outcome, 1)
	go func() {
		resp, err := c.Get(WithCaller(ctx, "alice"), path)
		firstDone <- outcome{resp, err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatalf("upstream request never started")
	}
	secondDone := make(chan outcome, 1)
	reached := make(chan struct{})
	go func() {
		close(reached)
		resp, err := c.Get(WithCaller(t.Context(), "bob"), path)
		secondDone <- outcome{resp, err}
	}()
	<-reached
	cancel()
	close(release)

	if first := <-firstDone; first.err != nil {
		t.Errorf("cancelled starter failed: %v", first.err)
	}
	second := <-secondDone
	if second.err != nil {
		t.Fatalf("merged waiter failed after the starter cancelled: %v", second.err)
	}
	if string(second.resp.Body) != `{"status":"ok"}` {
		t.Errorf("merged waiter body = %q, want the shared body", second.resp.Body)
	}
	if got := c.CallerCounts(); len(got) != 1 || got["alice"] != 1 {
		t.Errorf("CallerCounts = %v, want one upstream call counted against the starter (alice)", got)
	}
}
