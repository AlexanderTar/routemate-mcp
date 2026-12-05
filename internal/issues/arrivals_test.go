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

func arrivalsClient(t *testing.T, name string, paths *[]string) *tfl.Client {
	t.Helper()
	body := loadFixture(t, name)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*paths = append(*paths, r.URL.RequestURI())
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return tfl.New("test-key", tfl.WithBaseURL(srv.URL))
}

func TestFetchLineArrivals(t *testing.T) {
	var paths []string
	client := arrivalsClient(t, "arr_line_northern_kx.json", &paths)
	from := time.Date(2026, 12, 3, 11, 20, 0, 0, time.UTC)

	// The leg direction is capitalised; the backend takes it lower-case.
	got, err := issues.FetchLineArrivals(t.Context(), client, "northern", "940GZZLUKSX", "Inbound", from)
	if err != nil {
		t.Fatalf("FetchLineArrivals: %v", err)
	}
	if len(paths) != 1 {
		t.Fatalf("FetchLineArrivals made %d calls, want 1", len(paths))
	}
	if !strings.Contains(paths[0], "/Line/northern/Arrivals/940GZZLUKSX") || !strings.Contains(paths[0], "direction=inbound") {
		t.Errorf("FetchLineArrivals path = %q, want the line arrival with lower-case direction", paths[0])
	}
	if len(got) == 0 {
		t.Fatal("FetchLineArrivals found no departures in the fixture")
	}
	for i, dep := range got {
		if dep.Line != "northern" {
			t.Errorf("departure %d line = %q, want northern", i, dep.Line)
		}
		if dep.Expected.Before(from) {
			t.Errorf("departure %d expected %v, before the platform time %v", i, dep.Expected, from)
		}
		if i > 0 && got[i-1].Expected.After(dep.Expected) {
			t.Errorf("departures out of order at %d: %v after %v", i, got[i-1].Expected, dep.Expected)
		}
		if dep.Towards == "" {
			t.Errorf("departure %d dropped its destination", i)
		}
	}
}

func TestFetchArrivalsEscapesIDs(t *testing.T) {
	var paths []string
	client := arrivalsClient(t, "arr_line_northern_kx.json", &paths)
	from := time.Date(2026, 12, 3, 11, 20, 0, 0, time.UTC)

	if _, err := issues.FetchLineArrivals(t.Context(), client, "a/b", "c d", "Inbound", from); err != nil {
		t.Fatalf("FetchLineArrivals: %v", err)
	}
	if _, err := issues.FetchStopArrivals(t.Context(), client, "e/f", from); err != nil {
		t.Fatalf("FetchStopArrivals: %v", err)
	}
	if len(paths) != 2 {
		t.Fatalf("arrivals fetchers made %d calls, want 2", len(paths))
	}
	if got := paths[0]; !strings.Contains(got, "/Line/a%2Fb/Arrivals/c%20d") || !strings.Contains(got, "direction=inbound") {
		t.Errorf("FetchLineArrivals path = %q, want escaped ids and lower-case direction", got)
	}
	if got := paths[1]; !strings.Contains(got, "/StopPoint/e%2Ff/Arrivals") {
		t.Errorf("FetchStopArrivals path = %q, want the escaped stop id", got)
	}
}

func TestFetchLineArrivalsKeepsOnlyLegDirection(t *testing.T) {
	// A mixed board: the leg runs Inbound (capitalised), the backend
	// lower-cases directions. Only the leg's direction comes back.
	body := `[
		{"lineId":"northern","towards":"Morden","direction":"inbound","expectedArrival":"2026-12-03T11:25:00Z"},
		{"lineId":"northern","towards":"High Barnet","direction":"outbound","expectedArrival":"2026-12-03T11:26:00Z"},
		{"lineId":"northern","towards":"Morden","direction":"inbound","expectedArrival":"2026-12-03T11:27:00Z"}
	]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	client := tfl.New("test-key", tfl.WithBaseURL(srv.URL))
	from := time.Date(2026, 12, 3, 11, 20, 0, 0, time.UTC)

	got, err := issues.FetchLineArrivals(t.Context(), client, "northern", "940GZZLUKSX", "Inbound", from)
	if err != nil {
		t.Fatalf("FetchLineArrivals: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("FetchLineArrivals = %d departures, want the 2 inbound ones", len(got))
	}
	for _, dep := range got {
		if dep.Direction != "inbound" {
			t.Errorf("FetchLineArrivals returned %q running, want only inbound", dep.Direction)
		}
	}
}

func TestFilterDeparturesMixedBoard(t *testing.T) {
	at := func(min int) time.Time {
		return time.Date(2026, 12, 3, 11, min, 0, 0, time.UTC)
	}
	deps := []issues.Departure{
		{Line: "northern", Towards: "Morden", Direction: "inbound", Expected: at(25)},
		{Line: "northern", Towards: "High Barnet", Direction: "outbound", Expected: at(24)},
		{Line: "northern", Towards: "Morden", Direction: "inbound", Expected: at(27)},
		{Line: "victoria", Towards: "Brixton", Direction: "outbound", Expected: at(23)},
	}
	got := issues.FilterDepartures(deps, "northern", "Outbound")
	if len(got) != 1 {
		t.Fatalf("FilterDepartures = %d departures, want the 1 outbound northern one", len(got))
	}
	if got[0].Towards != "High Barnet" {
		t.Errorf("FilterDepartures kept %q, want the outbound train", got[0].Towards)
	}
}

func TestFetchStopArrivals(t *testing.T) {
	var paths []string
	client := arrivalsClient(t, "arr_bus_brixton.json", &paths)
	from := time.Date(2026, 12, 3, 11, 20, 0, 0, time.UTC)

	got, err := issues.FetchStopArrivals(t.Context(), client, "490000031S", from)
	if err != nil {
		t.Fatalf("FetchStopArrivals: %v", err)
	}
	if len(paths) != 1 || !strings.Contains(paths[0], "/StopPoint/490000031S/Arrivals") {
		t.Errorf("FetchStopArrivals path = %v, want the stop arrivals", paths)
	}
	if len(got) == 0 {
		t.Fatal("FetchStopArrivals found no departures in the fixture")
	}

	// Narrow the board to the leg's line and capitalised direction.
	filtered := issues.FilterDepartures(got, "133", "Outbound")
	if len(filtered) == 0 {
		t.Fatal("FilterDepartures found no 133 departures in the fixture")
	}
	for i, dep := range filtered {
		if dep.Line != "133" {
			t.Errorf("filtered departure %d line = %q, want 133", i, dep.Line)
		}
		if i > 0 && filtered[i-1].Expected.After(dep.Expected) {
			t.Errorf("filtered departures out of order at %d", i)
		}
	}
	if rest := issues.FilterDepartures(got, "999", "Outbound"); len(rest) != 0 {
		t.Errorf("FilterDepartures for an absent line = %d departures, want 0", len(rest))
	}
}
