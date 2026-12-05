package mcpserver

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// besideKingsCross is a point among the recorded docks.
const besideKingsCross = "51.5308,-0.1219"

func TestFindPlacesBikeDocks(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		// want lists the places found, in order: docks as "id
		// bikes/e-bikes/empty", other places by id.
		want []string
	}{
		{
			// The dock on Cromer Street is locked and left out.
			name: "near a point, nearest first",
			args: map[string]any{"query": besideKingsCross, "types": []string{"bike_dock"}},
			want: []string{"BikePoints_798 14/6/13", "BikePoints_4 13/5/8", "BikePoints_593 18/1/0", "BikePoints_1 5/0/9"},
		},
		{
			name: "by name",
			args: map[string]any{"query": "king's cross", "types": []string{"bike_dock"}, "near": besideKingsCross, "limit": 2},
			want: []string{"BikePoints_798 14/6/13", "BikePoints_4 13/5/8"},
		},
		{
			name: "around a station",
			args: map[string]any{"query": "940GZZLUKSX", "types": []string{"bike_dock"}, "limit": 1},
			want: []string{"BikePoints_798 14/6/13"},
		},
		{
			name: "by id",
			args: map[string]any{"query": "BikePoints_2", "types": []string{"bike_dock"}},
			want: []string{"BikePoints_2 4/0/30"},
		},
		{
			name: "a station and the docks around it",
			args: map[string]any{"query": "940GZZLUKSX", "types": []string{"station", "bike_dock"}, "limit": 2},
			want: []string{"940GZZLUKSX", "BikePoints_798 14/6/13"},
		},
		{
			name: "no docks around",
			args: map[string]any{"query": "51.40,-0.30", "types": []string{"bike_dock"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := connect(t, testServer(t, newBackend(t)))
			var got []string
			for _, place := range objects(answered(t, session, "find_places", tc.args)["places"]) {
				found := field(place, "id")
				if place["type"] == "bike_dock" {
					found = fmt.Sprintf("%s %v/%v/%v", found, place["bikes"], place["e_bikes"], place["empty_docks"])
					if place["name"] == "" || place["lat"] == nil || place["lon"] == nil {
						t.Errorf("dock %v lacks a name or coordinates", place)
					}
				}
				got = append(got, found)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("found %v, want %v", got, tc.want)
			}
		})
	}
}

// Dock counts change by the minute: the answer says so and reads them again.
func TestFindPlacesRereadsDockCounts(t *testing.T) {
	clock := &fakeClock{now: testNow}
	backend := newBackend(t)
	client := tfl.New("test-key", tfl.WithHTTPClient(&http.Client{Transport: backend}), tfl.WithClock(clock))
	session := connect(t, New(Config{Client: client, TokenKey: testTokenKey, Now: clock.Now}))
	args := map[string]any{"query": "BikePoints_2", "types": []string{"bike_dock"}}
	first := answered(t, session, "find_places", args)
	backend.mu.Lock()
	backend.bikesBody = strings.Replace(string(backend.fixture("bikepoint.json")), `"commonName":"Phillimore Gardens, Kensington"`, `"commonName":"Phillimore Gardens"`, 1)
	backend.mu.Unlock()
	clock.advance(2 * time.Minute)
	second := answered(t, session, "find_places", args)
	if name := objects(second["places"])[0]["name"]; name != "Phillimore Gardens" {
		t.Errorf("name = %v, want the dock read again", name)
	}
	if minutes := first["valid_for_minutes"].(float64); minutes > 5 {
		t.Errorf("valid_for_minutes = %v for live counts", minutes)
	}
}

func TestFindPlacesBikeDockFeedDown(t *testing.T) {
	backend := newBackend(t)
	backend.fail = []string{"/BikePoint"}
	got := call(t, connect(t, testServer(t, backend)), "find_places", map[string]any{"query": besideKingsCross, "types": []string{"bike_dock"}})
	if !got.isError || !strings.Contains(got.text, "retry") {
		t.Errorf("answer = %s, want an error saying to retry", got.text)
	}
}
