package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// crowdClock is a manually advanced clock for the live cache.
type crowdClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *crowdClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *crowdClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	at := c.now.Add(d)
	c.mu.Unlock()
	ch <- at
	return ch
}

// crowdBackend serves the recorded typical profile and a configurable live
// reading, counting live calls. The client and the live cache share clock
// so both layers expire together.
func crowdBackend(t *testing.T, live *string, liveCalls *int, clock *crowdClock) *tfl.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/Live") {
			*liveCalls++
			_, _ = w.Write([]byte(*live))
			return
		}
		_, _ = w.Write(loadFixture(t, "crowd_typ_kx_all_days.json"))
	}))
	t.Cleanup(srv.Close)
	return tfl.New("test-key", tfl.WithBaseURL(srv.URL), tfl.WithClock(clock))
}

// Trips starting within the hour use the live reading; later trips use the
// typical profile for the weekday and quarter-hour. The live reading is
// cached, so a second trip minutes later makes no new upstream call.
func TestJoinCrowdingLiveVsTypical(t *testing.T) {
	live := `{"dataAvailable":true,"percentageOfBaseline":0.95,"timeUtc":"2026-12-02T11:55:00.000Z"}`
	var liveCalls int
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clock := &crowdClock{now: now}
	client := crowdBackend(t, &live, &liveCalls, clock)
	profile, err := issues.FetchTypical(t.Context(), client, "940GZZLUKSX")
	if err != nil {
		t.Fatalf("FetchTypical: %v", err)
	}
	if profile == nil || !profile.Found {
		t.Fatal("FetchTypical found no profile in the fixture")
	}
	// Thursday 18:00 is a busy quarter-hour in the recorded profile, 03:00
	// is empty.
	if value, ok := issues.TypicalAt(profile, time.Date(2026, 12, 3, 18, 7, 0, 0, time.UTC)); !ok || value < 0.4 {
		t.Fatalf("TypicalAt Thursday 18:07 = %v, %v, want a busy band", value, ok)
	}
	if value, ok := issues.TypicalAt(profile, time.Date(2026, 12, 3, 3, 7, 0, 0, time.UTC)); !ok || value >= 0.4 {
		t.Fatalf("TypicalAt Thursday 03:07 = %v, %v, want a quiet band", value, ok)
	}
	// Sunday at the same quarter-hour is quieter, so the weekday is
	// exercised: a lookup ignoring it would return Thursday's busy band.
	if value, ok := issues.TypicalAt(profile, time.Date(2026, 12, 6, 18, 7, 0, 0, time.UTC)); !ok || value >= 0.4 {
		t.Fatalf("TypicalAt Sunday 18:07 = %v, %v, want the quiet Sunday band", value, ok)
	}

	cache := issues.NewCrowdCache(client, clock)
	typical := map[string]*issues.Typical{"940GZZLUKSX": profile}
	soon := issues.Leg{
		Line: "northern", Direction: "Southbound",
		Stops: []string{"940GZZLUKSX"},
		Start: now.Add(30 * time.Minute), End: now.Add(50 * time.Minute),
	}
	later := issues.Leg{
		Line: "northern", Direction: "Southbound",
		Stops: []string{"940GZZLUKSX"},
		Start: time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 12, 3, 3, 20, 0, 0, time.UTC),
	}
	got := issues.JoinCrowding(t.Context(), soon, []issues.StationStop{{ID: "940GZZLUKSX", Name: "King's Cross St. Pancras"}}, typical, cache, now)
	if len(got) != 1 {
		t.Fatalf("JoinCrowding soon trip = %d issues, want 1 live issue", len(got))
	}
	if got[0].Kind != issues.KindCrowding {
		t.Errorf("JoinCrowding kind = %q, want crowding", got[0].Kind)
	}
	if got[0].Severity != issues.SeverityMinor {
		t.Errorf("JoinCrowding soon severity = %q, want minor for the busy live reading", got[0].Severity)
	}
	if !strings.Contains(got[0].Text, "King's Cross St. Pancras") {
		t.Errorf("JoinCrowding text names no station: %q", got[0].Text)
	}
	if strings.Contains(got[0].Text, "940GZZLUKSX") {
		t.Errorf("JoinCrowding text shows the NaPTAN id instead of the station name: %q", got[0].Text)
	}
	got = issues.JoinCrowding(t.Context(), later, []issues.StationStop{{ID: "940GZZLUKSX", Name: "King's Cross St. Pancras"}}, typical, cache, now)
	if len(got) != 1 {
		t.Fatalf("JoinCrowding later trip = %d issues, want 1 typical issue", len(got))
	}
	if got[0].Severity != issues.SeverityInfo {
		t.Errorf("JoinCrowding later severity = %q, want info for the quiet typical band", got[0].Severity)
	}
	if liveCalls != 1 {
		t.Errorf("live backend called %d times, want 1 (cached)", liveCalls)
	}
	clock.now = now.Add(time.Minute)
	issues.JoinCrowding(t.Context(), soon, []issues.StationStop{{ID: "940GZZLUKSX", Name: "King's Cross St. Pancras"}}, typical, cache, now)
	if liveCalls != 1 {
		t.Errorf("live backend called %d times after a minute, want still 1", liveCalls)
	}
	clock.now = now.Add(6 * time.Minute)
	issues.JoinCrowding(t.Context(), soon, []issues.StationStop{{ID: "940GZZLUKSX", Name: "King's Cross St. Pancras"}}, typical, cache, now)
	if liveCalls != 2 {
		t.Errorf("live backend called %d times after cache expiry, want 2", liveCalls)
	}
}

// When no live reading is available the trip still gets its typical band.
func TestJoinCrowdingLiveUnavailableFallsBack(t *testing.T) {
	live := `{"dataAvailable":false,"percentageOfBaseline":0}`
	var liveCalls int
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clock := &crowdClock{now: now}
	client := crowdBackend(t, &live, &liveCalls, clock)
	profile, err := issues.FetchTypical(t.Context(), client, "940GZZLUKSX")
	if err != nil {
		t.Fatalf("FetchTypical: %v", err)
	}
	cache := issues.NewCrowdCache(client, clock)
	leg := issues.Leg{
		Line: "northern", Direction: "Southbound",
		Stops: []string{"940GZZLUKSX"},
		Start: now.Add(30 * time.Minute), End: now.Add(50 * time.Minute),
	}
	got := issues.JoinCrowding(t.Context(), leg, []issues.StationStop{{ID: "940GZZLUKSX", Name: "King's Cross St. Pancras"}},
		map[string]*issues.Typical{"940GZZLUKSX": profile}, cache, now)
	if len(got) != 1 {
		t.Fatalf("JoinCrowding without live = %d issues, want 1 typical fallback", len(got))
	}
	if got[0].Severity != issues.SeverityInfo {
		t.Errorf("JoinCrowding fallback severity = %q, want info for the quiet band", got[0].Severity)
	}
	if liveCalls != 1 {
		t.Errorf("live backend called %d times, want 1 attempt before falling back", liveCalls)
	}
}
