package mcpserver

import (
	"slices"
	"strings"
	"testing"
)

func TestFindPlaces(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  map[string]any
		count int
		first string
		types []string
	}{
		{name: "station and stop matches", args: map[string]any{"query": "brixton"}, count: 5, first: "HUBBRX", types: []string{"station", "stop"}},
		{name: "limit", args: map[string]any{"query": "brixton", "limit": 2}, count: 2, first: "HUBBRX", types: []string{"station", "stop"}},
		{name: "type filter", args: map[string]any{"query": "brixton", "types": []string{"stop"}, "limit": 3}, count: 3, first: "490000031E", types: []string{"stop"}},
		{
			name:  "nearest first",
			args:  map[string]any{"query": "brixton", "near": "51.46214,-0.11528", "limit": 1},
			count: 1, first: "490000031S", types: []string{"stop"},
		},
		{name: "postcode", args: map[string]any{"query": "SE1 9SG"}, count: 1, types: []string{"postcode"}},
		{name: "coordinates", args: map[string]any{"query": "51.5,-0.12"}, count: 1, types: []string{"coordinates"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := connect(t, testServer(t, newBackend(t)))
			places := objects(answered(t, session, "find_places", tc.args)["places"])
			if len(places) != tc.count {
				t.Fatalf("found %d places, want %d: %v", len(places), tc.count, places)
			}
			if id, _ := places[0]["id"].(string); id != tc.first {
				t.Errorf("first place id = %q, want %q", id, tc.first)
			}
			for _, place := range places {
				kind, _ := place["type"].(string)
				if !slices.Contains(tc.types, kind) {
					t.Errorf("place %v has type %q, want one of %v", place["name"], kind, tc.types)
				}
				if place["name"] == "" || place["lat"] == nil || place["lon"] == nil {
					t.Errorf("place %v lacks a name or coordinates", place)
				}
			}
		})
	}
}

func TestFindPlacesReportsStationLines(t *testing.T) {
	session := connect(t, testServer(t, newBackend(t)))
	places := objects(answered(t, session, "find_places", map[string]any{"query": "brixton", "limit": 1})["places"])
	lines, _ := places[0]["lines"].([]any)
	if !slices.Contains(lines, any("victoria")) {
		t.Errorf("Brixton lines = %v, want victoria among them", lines)
	}
}

// Every refusal says how to fix the call.
func TestFindPlacesErrorsSayHowToFix(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		fail []string
		want []string
	}{
		{name: "backend down, name", args: map[string]any{"query": "brixton"}, fail: []string{"/"}, want: []string{"unavailable", "retry"}},
		{name: "backend down, id", args: map[string]any{"query": "HUBBRX"}, fail: []string{"/"}, want: []string{"unavailable", "retry"}},
		{name: "backend down, postcode", args: map[string]any{"query": "SE1 9SG"}, fail: []string{"/"}, want: []string{"unavailable", "retry"}},
		{name: "backend down, address", args: map[string]any{"query": "1 Any Street SE1 9SG"}, fail: []string{"/"}, want: []string{"unavailable", "retry"}},
		{name: "limit too high", args: map[string]any{"query": "brixton", "limit": 20}, want: []string{"limit", "1 to 10"}},
		{name: "limit below one", args: map[string]any{"query": "brixton", "limit": -1}, want: []string{"limit", "1 to 10"}},
		{name: "unknown type", args: map[string]any{"query": "brixton", "types": []string{"metro"}}, want: []string{"metro", "station", "postcode"}},
		{name: "near is not a point", args: map[string]any{"query": "brixton", "near": "x"}, want: []string{"near", "51.5308,-0.1219"}},
		{name: "empty query", args: map[string]any{"query": " "}, want: []string{"query", "postcode"}},
		{name: "unresolvable query", args: map[string]any{"query": "zzz-no-such-place"}, want: []string{"query", "postcode", "lat,lon"}},
		// Docks are never listed around a guess at which place was meant.
		{name: "docks near an ambiguous venue", args: map[string]any{"query": "Gymboree Twin Hall", "types": []string{"bike_dock"}}, want: []string{"query", "did you mean Twin Hall?"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newBackend(t)
			backend.fail = tc.fail
			got := call(t, connect(t, testServer(t, backend)), "find_places", tc.args)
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
