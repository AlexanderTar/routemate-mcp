//go:build live

// Live smoke tests: real calls to the open data API on the key in
// TFL_APP_KEY. Run them with
//
//	go test -tags live -count=1 ./...
//
// They check the shape of the answers, never what the network is doing
// today.
package mcpserver

import (
	"bytes"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// liveSession connects to the server on the real backend and clock.
func liveSession(t *testing.T) (*mcp.ClientSession, string) {
	t.Helper()
	key := os.Getenv("TFL_APP_KEY")
	if key == "" {
		t.Fatal("the live tests need your open data key in TFL_APP_KEY")
	}
	client := tfl.New(key, tfl.WithHTTPClient(&http.Client{Timeout: 30 * time.Second}))
	return connect(t, New(Config{Client: client, TokenKey: testTokenKey})), key
}

// liveAnswer is answered, plus: no answer carries the key.
func liveAnswer(t *testing.T, session *mcp.ClientSession, key, name string, args map[string]any) map[string]any {
	t.Helper()
	got := call(t, session, name, args)
	raw := []byte(got.text)
	if bytes.Contains(raw, []byte(key)) || !bytes.Equal(raw, tfl.ScrubAppKey(raw)) {
		t.Fatalf("%s answer carries a key", name)
	}
	return answered(t, session, name, args)
}

// nextWeekday is the first such day at least two days ahead, in London, so
// a plan for it is never a live one.
func nextWeekday(day time.Weekday) string {
	at := time.Now().In(ref.London()).AddDate(0, 0, 2)
	for at.Weekday() != day {
		at = at.AddDate(0, 0, 1)
	}
	return at.Format(time.DateOnly)
}

// checkPlan checks the shape of one plan answer and returns its options.
func checkPlan(t *testing.T, got map[string]any) []map[string]any {
	t.Helper()
	options := objects(got["options"])
	if len(options) == 0 {
		t.Fatalf("no options; notice %v, unavailable feeds %v", got["notice"], got["unavailable_feeds"])
	}
	for _, option := range options {
		depart, err := time.Parse(time.RFC3339, option["depart"].(string))
		if err != nil {
			t.Errorf("option %v depart: %v", option["id"], err)
		}
		arrive, err := time.Parse(time.RFC3339, option["arrive"].(string))
		if err != nil {
			t.Errorf("option %v arrive: %v", option["id"], err)
		}
		if !arrive.After(depart) {
			t.Errorf("option %v arrives %v, not after leaving %v", option["id"], arrive, depart)
		}
		if token, _ := option["route_token"].(string); token == "" {
			t.Errorf("option %v has no route_token", option["id"])
		}
		legs := objects(option["legs"])
		if len(legs) == 0 {
			t.Errorf("option %v has no legs", option["id"])
		}
		for _, leg := range legs {
			if mode, _ := leg["mode"].(string); mode == "" {
				t.Errorf("option %v has a leg without a mode", option["id"])
			}
		}
	}
	for _, place := range objects(got["assumed_places"]) {
		lat, _ := place["lat"].(float64)
		lon, _ := place["lon"].(float64)
		if lat < 51 || lat > 52 || lon < -1 || lon > 0.5 {
			t.Errorf("%v resolved to %v at %v,%v, outside London", place["role"], place["name"], lat, lon)
		}
	}
	return options
}

func TestLivePlans(t *testing.T) {
	session, key := liveSession(t)
	saturday, sunday := nextWeekday(time.Saturday), nextWeekday(time.Sunday)
	for _, tc := range []struct {
		name       string
		args       map[string]any
		confidence string
	}{
		{
			name:       "stations now",
			args:       map[string]any{"from": "940GZZLUKSX", "to": "940GZZLUCYF"},
			confidence: "live",
		},
		{
			name:       "postcode to a street address now",
			args:       map[string]any{"from": "SE1 9SG", "to": "20 Air Street, London W1B 5AN"},
			confidence: "live",
		},
		{
			name: "step-free from names now",
			args: map[string]any{
				"from": "Brixton", "to": "King's Cross St. Pancras",
				"preferences": map[string]any{"accessibility": []string{"step_free_to_platform"}},
			},
			confidence: "live",
		},
		{
			name:       "arrive by on Saturday",
			args:       map[string]any{"from": "Dalston Junction", "to": "Canada Water", "arrive_by": saturday + "T14:00"},
			confidence: "planned",
		},
		{
			name:       "leaving on Sunday morning",
			args:       map[string]any{"from": "51.4627,-0.1145", "to": "51.5036,-0.0183", "depart_at": sunday + "T09:00"},
			confidence: "planned",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := liveAnswer(t, session, key, "plan_journey", tc.args)
			options := checkPlan(t, got)
			if got["confidence"] != tc.confidence {
				t.Errorf("confidence = %v, want %v", got["confidence"], tc.confidence)
			}
			// The route token is enough to re-check the first option.
			checked := liveAnswer(t, session, key, "check_route", map[string]any{"route_token": options[0]["route_token"]})
			switch checked["status"] {
			case "ok", "degraded", "blocked":
			default:
				t.Errorf("check_route status = %v", checked["status"])
			}
		})
	}
}

func TestLiveOtherTools(t *testing.T) {
	session, key := liveSession(t)
	saturday, sunday := nextWeekday(time.Saturday), nextWeekday(time.Sunday)

	places := objects(liveAnswer(t, session, key, "find_places", map[string]any{"query": "Canary Wharf"})["places"])
	if len(places) == 0 {
		t.Errorf("find_places found nothing for Canary Wharf")
	}
	docks := objects(liveAnswer(t, session, key, "find_places", map[string]any{"query": "51.5308,-0.1219", "types": []string{"bike_dock"}})["places"])
	if len(docks) == 0 {
		t.Errorf("find_places found no bike dock near King's Cross")
	}
	liveAnswer(t, session, key, "get_departures", map[string]any{"stop": "940GZZLUKSX"})
	if lines := objects(liveAnswer(t, session, key, "get_line_status", map[string]any{})["lines"]); len(lines) == 0 {
		t.Errorf("get_line_status listed no rail line")
	}
	liveAnswer(t, session, key, "get_line_status", map[string]any{"from": saturday, "to": sunday})
	liveAnswer(t, session, key, "get_station_access", map[string]any{"station": "940GZZLUKSX"})
}
