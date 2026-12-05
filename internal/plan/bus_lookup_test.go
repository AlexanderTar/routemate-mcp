package plan

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// slowBusBackend answers the bus stop feeds after a fixed latency and counts
// them; everything else comes from the recorded fixtures at once. Each pair
// has a near stop, on every route, and a far stop. The near stop of each
// pair in shut is closed, and the closure names the pair.
type slowBusBackend struct {
	*fakeBackend
	latency time.Duration
	pairs   []string
	shut    []string
	broken  string
	// elsewhere is one more closed stop, filed under a pair no leg uses.
	elsewhere string

	mu       sync.Mutex
	lookups  map[string]int
	inFlight int
	peak     int
}

func (s *slowBusBackend) RoundTrip(req *http.Request) (*http.Response, error) {
	path := req.URL.EscapedPath()
	answer := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	switch {
	case strings.HasSuffix(path, "/Mode/bus/Disruption"):
		closures := make([]string, len(s.shut))
		for i, pair := range s.shut {
			closures[i] = `{"atcoCode":"` + pair + `-near","stationAtcoCode":"` + pair + `","commonName":"Shut stop",` +
				`"description":"Stop closed","fromDate":"2026-12-01T00:00:00Z","toDate":"2026-12-31T00:00:00Z"}`
		}
		if s.elsewhere != "" {
			closures = append(closures, `{"atcoCode":"`+s.elsewhere+`","stationAtcoCode":"490GELSEWHERE","commonName":"Shut stop",`+
				`"description":"Stop closed","fromDate":"2026-12-01T00:00:00Z","toDate":"2026-12-31T00:00:00Z"}`)
		}
		return answer(200, "["+strings.Join(closures, ",")+"]")
	case strings.Contains(path, "/Route/Sequence/"):
		time.Sleep(s.latency)
		stops := make([]string, len(s.pairs))
		for i, pair := range s.pairs {
			stops[i] = `{"id":"` + pair + `-near"}`
		}
		return answer(200, `{"stopPointSequences":[{"stopPoint":[`+strings.Join(stops, ",")+`]}]}`)
	case strings.HasPrefix(path, "/StopPoint/490") && !strings.Contains(path, ",") && !strings.HasSuffix(path, "/Disruption"):
		pair := strings.TrimPrefix(path, "/StopPoint/")
		s.mu.Lock()
		s.lookups[pair]++
		s.inFlight++
		s.peak = max(s.peak, s.inFlight)
		s.mu.Unlock()
		time.Sleep(s.latency)
		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()
		if pair == s.broken {
			return answer(500, `{}`)
		}
		return answer(200, `{"children":[{"id":"`+pair+`-far"},{"id":"`+pair+`-near"}]}`)
	}
	return s.fakeBackend.RoundTrip(req)
}

// busPairs lists the stop pairs the recorded bus journey boards, passes and
// leaves at, with one that the first option's bus passes.
func busPairs(t *testing.T) (pairs []string, passed string) {
	t.Helper()
	options, err := parseJourneyResults((&fakeBackend{t: t}).fixture("j_bus_only.json"))
	if err != nil {
		t.Fatalf("parseJourneyResults: %v", err)
	}
	for _, option := range options {
		for _, leg := range option.Legs {
			for _, stop := range leg.Stops {
				if leg.Mode == "bus" && strings.HasPrefix(stop, "490G") && !slices.Contains(pairs, stop) {
					pairs = append(pairs, stop)
				}
			}
		}
	}
	if len(pairs) < 16 {
		t.Fatalf("the fixture has %d stop pairs, want enough to tell sequential from concurrent", len(pairs))
	}
	first := slices.IndexFunc(options[0].Legs, func(l Leg) bool { return l.Mode == "bus" })
	return pairs, options[0].Legs[first].Stops[1]
}

// planBus plans the recorded bus journey over backend.
func planBus(t *testing.T, backend *slowBusBackend) Result {
	t.Helper()
	planner := NewPlanner(tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend})))
	planner.Now = func() time.Time { return time.Date(2026, time.December, 3, 15, 0, 0, 0, time.UTC) }
	got, err := planner.Plan(t.Context(), "SW2 1RW", "SE1 9SG", Preferences{}, Times{DepartAt: "2026-12-03T11:19:00+00:00"}, CallOptions{})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return got
}

func flagsClosedStop(got Result) bool {
	return slices.ContainsFunc(got.Options, func(o Option) bool {
		return slices.ContainsFunc(o.Legs, func(l Leg) bool { return hasKind(&l, issues.KindBusStopClosure) })
	})
}

func TestBusStopLookups(t *testing.T) {
	pairs, _ := busPairs(t)
	for _, tc := range []struct {
		name   string
		broken string
	}{
		{name: "every lookup answers"},
		{name: "one lookup fails", broken: pairs[len(pairs)-1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend := &slowBusBackend{
					fakeBackend: &fakeBackend{t: t, journey: "j_bus_only.json"},
					latency:     time.Second,
					pairs:       pairs,
					shut:        pairs,
					broken:      tc.broken,
					lookups:     map[string]int{},
				}
				start := time.Now()
				got := planBus(t, backend)

				if took, limit := time.Since(start), time.Duration(len(pairs)/2)*backend.latency; took > limit {
					t.Errorf("plan over %d stop pairs took %v at %v a lookup, want at most %v", len(pairs), took, backend.latency, limit)
				}
				if backend.peak > 16 {
					t.Errorf("%d lookups were in flight at once, want a small bound", backend.peak)
				}
				for _, pair := range pairs {
					if n := backend.lookups[pair]; n != 1 && pair != tc.broken {
						t.Errorf("pair %s was looked up %d times, want once", pair, n)
					}
				}
				if !flagsClosedStop(got) {
					t.Errorf("no leg carries the closure of the stop it passes")
				}
			})
		})
	}
}

// A pair none of whose stops is closed cannot add an issue, so it costs no
// request.
func TestBusStopLookupsOnlyWhereAStopIsShut(t *testing.T) {
	pairs, passed := busPairs(t)
	backend := &slowBusBackend{
		fakeBackend: &fakeBackend{t: t, journey: "j_bus_only.json"},
		pairs:       pairs,
		shut:        []string{passed},
		lookups:     map[string]int{},
	}
	got := planBus(t, backend)

	for _, pair := range pairs {
		want := 0
		if pair == passed {
			want = 1
		}
		if n := backend.lookups[pair]; n != want {
			t.Errorf("pair %s was looked up %d times, want %d", pair, n, want)
		}
	}
	if !flagsClosedStop(got) {
		t.Errorf("no leg carries the closure of the stop it passes")
	}
}

// A boarding stop the route does not list is not a pair, so the closure feed
// says nothing about its neighbours: it is still looked up.
func TestBusStopLookupsFollowASingleStopToItsNeighbour(t *testing.T) {
	const boarding = "490000031S" // where the recorded 415 and 133 are boarded
	pairs, _ := busPairs(t)
	backend := &slowBusBackend{
		fakeBackend: &fakeBackend{t: t, journey: "j_bus_only.json"},
		pairs:       append(pairs, boarding),
		elsewhere:   boarding + "-near",
		lookups:     map[string]int{},
	}
	got := planBus(t, backend)

	if !flagsClosedStop(got) {
		t.Errorf("no leg carries the closure next to its boarding stop")
	}
}
