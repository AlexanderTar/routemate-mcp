package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// nowBackend serves an empty line-status list and records the path.
func nowBackend(t *testing.T, paths *[]string, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*paths = append(*paths, r.URL.RequestURI())
		_, _ = w.Write([]byte(body))
	}))
}

func TestFetchNowBuildsIDs(t *testing.T) {
	var paths []string
	srv := nowBackend(t, &paths, `[]`)
	t.Cleanup(srv.Close)
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL))

	if _, err := issues.FetchNow(t.Context(), client, []string{"northern", "jubilee"}); err != nil {
		t.Fatalf("FetchNow: %v", err)
	}
	if len(paths) != 1 {
		t.Fatalf("FetchNow made %d calls, want 1", len(paths))
	}
	got := paths[0]
	if !strings.Contains(got, "northern") || !strings.Contains(got, "jubilee") || !strings.Contains(got, "detail=true") {
		t.Errorf("FetchNow path = %q, want both line ids and detail=true", got)
	}
}

func TestFetchWindowBuildsDates(t *testing.T) {
	var paths []string
	srv := nowBackend(t, &paths, `[]`)
	t.Cleanup(srv.Close)
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL))
	start := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)

	if _, err := issues.FetchWindow(t.Context(), client, []string{"bakerloo", "windrush"}, start, end); err != nil {
		t.Fatalf("FetchWindow: %v", err)
	}
	if len(paths) != 1 {
		t.Fatalf("FetchWindow made %d calls, want 1", len(paths))
	}
	got := paths[0]
	// Multi-day spans use full timestamps: a date-only end is midnight at
	// the start of the end date, dropping works on its last day.
	for _, want := range []string{"bakerloo", "windrush", "2026-12-05T00:00:00", "2026-12-07T00:00:00", "detail=true"} {
		if !strings.Contains(got, want) {
			t.Errorf("FetchWindow path = %q, want %q", got, want)
		}
	}
}

func TestFetchNowEscapesIDs(t *testing.T) {
	var paths []string
	srv := nowBackend(t, &paths, `[]`)
	t.Cleanup(srv.Close)
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL))

	if _, err := issues.FetchNow(t.Context(), client, []string{"a/b", "c d"}); err != nil {
		t.Fatalf("FetchNow: %v", err)
	}
	if len(paths) != 1 {
		t.Fatalf("FetchNow made %d calls, want 1", len(paths))
	}
	got := paths[0]
	for _, want := range []string{"a%2Fb", "c%20d"} {
		if !strings.Contains(got, want) {
			t.Errorf("FetchNow path = %q, want escaped %q", got, want)
		}
	}
	if strings.Contains(got, "a/b") {
		t.Errorf("FetchNow path = %q, line id went in unescaped", got)
	}
}

func TestFetchSkipsUnparseableValidity(t *testing.T) {
	// An entry whose validity periods cannot be parsed must not come back
	// as an always-on issue: the window is unknown, not everywhere.
	body := `[{"id":"bakerloo","lineStatuses":[{"statusSeverity":5,"statusSeverityDescription":"Part Closure","reason":"Weekend works","validityPeriods":[{"fromDate":"not-a-date","toDate":"also-bad"}],"disruption":{"category":"PlannedWork","affectedRoutes":[{"direction":"inbound","isEntireRouteSection":false,"routeSectionNaptanEntrySequence":[{"stopPoint":{"naptanId":"940GZZLUHAW"}}]}]}}]}]`
	var paths []string
	srv := nowBackend(t, &paths, body)
	t.Cleanup(srv.Close)
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL))

	got, err := issues.FetchNow(t.Context(), client, []string{"bakerloo"})
	if err != nil {
		t.Fatalf("FetchNow: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("FetchNow kept %d entries with unparseable validity, want 0", len(got))
	}
}
