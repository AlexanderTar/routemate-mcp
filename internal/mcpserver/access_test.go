package mcpserver

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

func stationBackend(t *testing.T) *fakeBackend {
	t.Helper()
	backend := newBackend(t)
	backend.stationData = true
	return backend
}

// field reads a nested object field of a decoded answer as a string.
func field(object any, name string) string {
	fields, _ := object.(map[string]any)
	value, _ := fields[name].(string)
	return value
}

func TestGetStationAccess(t *testing.T) {
	const noFaults = `[]`
	for _, tc := range []struct {
		name    string
		station string
		lifts   string
		// level is the step-free level now, normal the level with every
		// lift working when that differs.
		level, normal string
		lines         map[string]string
		liftsOut      []string
		// notices is "severity text-fragment" per notice, worst first.
		notices  []string
		boarding []string
		crowded  bool
	}{
		{
			name: "only lift out, level boarding when it works", station: "940GZZLUOAK",
			level: "none", normal: "step_free_to_train", lines: map[string]string{"piccadilly": "none"},
			liftsOut: []string{"Oakwood"},
			notices:  []string{"minor faulty lift", "info faulty lift"},
			boarding: []string{"piccadilly Heathrow 2 centre doors on car 2", "piccadilly Oakwood 2 centre doors on car 5"},
		},
		{
			name: "lift working", station: "940GZZLUOAK", lifts: noFaults,
			level: "step_free_to_train", lines: map[string]string{"piccadilly": "step_free_to_train"},
			notices:  []string{"minor faulty lift", "info faulty lift"},
			boarding: []string{"piccadilly Heathrow 2 centre doors on car 2", "piccadilly Oakwood 2 centre doors on car 5"},
		},
		{
			name: "stairs and escalators only, with a notice", station: "940GZZLUPCO", lifts: noFaults,
			level: "none", lines: map[string]string{"victoria": "none"}, notices: []string{"minor escalator"},
		},
		{
			name: "some lines only", station: "HUBBAN", lifts: noFaults,
			level: "partial", lines: map[string]string{"central": "none", "northern": "step_free_to_train", "dlr": "step_free_to_platform"},
			notices: []string{"info escalators"},
		},
		{
			name: "a platform id of an interchange, with crowding", station: "940GZZLUKSX", lifts: noFaults,
			level: "step_free_to_train", lines: map[string]string{"hammersmith-city": "step_free_to_train", "national-rail": "unknown"}, crowded: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := stationBackend(t)
			backend.liftsBody = tc.lifts
			got := answered(t, connect(t, testServer(t, backend)), "get_station_access", map[string]any{"station": tc.station})
			if name := field(got["station"], "name"); name == "" {
				t.Errorf("station has no name: %v", got["station"])
			}
			stepFree, _ := got["step_free"].(map[string]any)
			if field(stepFree, "level") != tc.level || field(stepFree, "normal_level") != tc.normal {
				t.Errorf("step free = %q (normally %q), want %q (normally %q)", field(stepFree, "level"), field(stepFree, "normal_level"), tc.level, tc.normal)
			}
			levels := map[string]string{}
			for _, line := range objects(stepFree["lines"]) {
				levels[field(line, "line")] = field(line, "level")
			}
			for line, level := range tc.lines {
				if levels[line] != level {
					t.Errorf("%s level = %q, want %q (all: %v)", line, levels[line], level, levels)
				}
			}
			out := texts(got["lifts_out"])
			if len(out) != len(tc.liftsOut) {
				t.Fatalf("lifts out = %v, want %v", out, tc.liftsOut)
			}
			for i, want := range tc.liftsOut {
				if !strings.Contains(out[i], want) {
					t.Errorf("lift out %q does not mention %q", out[i], want)
				}
			}
			notices := objects(got["notices"])
			if len(notices) != len(tc.notices) {
				t.Fatalf("notices = %v, want %v", notices, tc.notices)
			}
			for i, want := range tc.notices {
				severity, about, _ := strings.Cut(want, " ")
				if !strings.Contains(field(notices[i], "text"), about) || field(notices[i], "severity") != severity || field(notices[i], "to") == "" {
					t.Errorf("notice %v, want a %s one with a window, about %q", notices[i], severity, about)
				}
			}
			var boarding []string
			for _, row := range objects(got["level_boarding"]) {
				boarding = append(boarding, field(row, "line")+" "+field(row, "towards")+" "+field(row, "where"))
			}
			if tc.boarding != nil {
				slices.Sort(boarding)
				if !slices.Equal(boarding, tc.boarding) {
					t.Errorf("level boarding = %q, want %q", boarding, tc.boarding)
				}
			}
			crowding := objects(got["crowding"])
			if (len(crowding) > 0) != tc.crowded {
				t.Fatalf("crowding = %v", crowding)
			}
			if tc.crowded {
				live, _ := crowding[0]["live_percent"].(float64)
				typical, _ := crowding[0]["typical_percent"].(float64)
				if live != 31 || typical <= 0 {
					t.Errorf("crowding = %v, want the live reading of 31 and a typical value", crowding[0])
				}
			}
		})
	}
}

// A feed that cannot be read is said to be unread, never taken as no
// faults or no notices.
func TestGetStationAccessSaysWhatItCouldNotRead(t *testing.T) {
	for _, tc := range []struct {
		name         string
		down         string
		lifts, notes bool
	}{
		{name: "lift faults", down: "/Disruptions/Lifts", lifts: true},
		{name: "station notices", down: "/Disruption", notes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := stationBackend(t)
			backend.fail = []string{tc.down}
			if tc.down == "/Disruption" {
				backend.fail = []string{"940GZZLUOAK/Disruption"}
			}
			got := answered(t, connect(t, testServer(t, backend)), "get_station_access", map[string]any{"station": "940GZZLUOAK"})
			lifts, _ := got["lifts_unavailable"].(bool)
			notes, _ := got["notices_unavailable"].(bool)
			if lifts != tc.lifts || notes != tc.notes {
				t.Errorf("lifts_unavailable = %v, notices_unavailable = %v", lifts, notes)
			}
			note, _ := got["note"].(string)
			if tc.lifts && note == "" {
				t.Error("no note that the step-free level may not hold today")
			}
		})
	}
}

// A fault naming a lift the station data does not have cannot be walked
// around, so the answer says the level may not allow for it.
func TestGetStationAccessWarnsOfAFaultItCannotPlace(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lifts string
		warns bool
	}{
		{name: "unknown lift", lifts: `[{"stationUniqueId":"940GZZLUOAK","disruptedLiftUniqueIds":["940GZZLUOAK-Lift-9"],"message":"Oakwood: faulty lift"}]`, warns: true},
		{name: "no lift named", lifts: `[{"stationUniqueId":"940GZZLUOAK","message":"Oakwood: faulty lift"}]`, warns: true},
		{name: "known lift", lifts: `[{"stationUniqueId":"940GZZLUOAK","disruptedLiftUniqueIds":["940GZZLUOAK-Lift-1"],"message":"Oakwood: faulty lift"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := stationBackend(t)
			backend.liftsBody = tc.lifts
			got := answered(t, connect(t, testServer(t, backend)), "get_station_access", map[string]any{"station": "940GZZLUOAK"})
			if note, _ := got["note"].(string); (note != "") != tc.warns {
				t.Errorf("note = %q, want a warning: %v", note, tc.warns)
			}
		})
	}
}

// A reused crowding reading dates the answer by when it was read.
func TestGetStationAccessDatesCachedData(t *testing.T) {
	clock := &fakeClock{now: testNow}
	backend := stationBackend(t)
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}), tfl.WithClock(clock))
	session := connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: clock.Now}))
	args := map[string]any{"station": "940GZZLUKSX"}
	first := answered(t, session, "get_station_access", args)
	// Past every other feed's lifetime, inside the live reading's.
	clock.advance(2 * time.Minute)
	second := answered(t, session, "get_station_access", args)
	if second["retrieved_at"] != first["retrieved_at"] {
		t.Errorf("retrieved_at = %v, want %v of the reused reading", second["retrieved_at"], first["retrieved_at"])
	}
}

// A platform id taken from an issue leads to its station.
func TestGetStationAccessAcceptsPlatformID(t *testing.T) {
	backend := stationBackend(t)
	got := answered(t, connect(t, testServer(t, backend)), "get_station_access", map[string]any{"station": "HUBABW-Plat01-WB-national-rail"})
	station, _ := got["station"].(map[string]any)
	if station["id"] != "HUBABW" {
		t.Errorf("station = %v, want the Abbey Wood hub HUBABW", got["station"])
	}
	if name, _ := station["name"].(string); !strings.Contains(name, "Abbey") {
		t.Errorf("station name = %q, want Abbey Wood", name)
	}
}

// Every refusal says how to fix the call.
func TestGetStationAccessErrorsSayHowToFix(t *testing.T) {
	for _, tc := range []struct {
		name    string
		station string
		fail    []string
		want    []string
	}{
		{name: "empty", station: " ", want: []string{"station", "find_places"}},
		{name: "a bus stop", station: "490000031S", want: []string{"station", "find_places"}},
		{name: "station data down", station: "940GZZLUOAK", fail: []string{"/stationdata"}, want: []string{"unavailable", "retry"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := stationBackend(t)
			backend.fail = tc.fail
			got := call(t, connect(t, testServer(t, backend)), "get_station_access", map[string]any{"station": tc.station})
			if !got.isError {
				t.Fatalf("answered %s, want an error", got.text)
			}
			for _, want := range tc.want {
				if !strings.Contains(got.text, want) {
					t.Errorf("error %q does not mention %q", got.text, want)
				}
			}
		})
	}
}
