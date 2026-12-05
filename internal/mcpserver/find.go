package mcpserver

import (
	"cmp"
	"context"
	json "encoding/json/v2"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/plan"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Place types find_places reports and filters on.
var placeTypes = []string{"station", "stop", "postcode", "address", "coordinates", "poi", bikeDock}

const (
	defaultPlaces = 5
	maxPlaces     = 10
)

type findInput struct {
	Query string   `json:"query" jsonschema:"station or stop name or id, UK postcode, street address, point of interest or lat,lon"`
	Near  string   `json:"near,omitempty" jsonschema:"lat,lon; nearest matches come first"`
	Types []string `json:"types,omitempty" jsonschema:"keep only these types: station, stop, postcode, address, coordinates, poi, bike_dock; bike docks are listed only when asked for"`
	Limit int      `json:"limit,omitzero" jsonschema:"most places to return, 1 to 10 (default 5)"`
}

type foundPlace struct {
	ID        string   `json:"id,omitempty"`
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Modes     []string `json:"modes,omitempty"`
	Lines     []string `json:"lines,omitempty"`
	Lat       float64  `json:"lat"`
	Lon       float64  `json:"lon"`
	Area      string   `json:"area,omitempty"`
	DistanceM *int     `json:"distance_m,omitempty"`
	Note      string   `json:"note,omitempty"`
	// Bike docks only.
	Bikes      *int `json:"bikes,omitempty" jsonschema:"bikes free to hire, e-bikes included"`
	EBikes     *int `json:"e_bikes,omitempty"`
	EmptyDocks *int `json:"empty_docks,omitempty"`
}

type findOutput struct {
	Attribution     string       `json:"attribution"`
	RetrievedAt     string       `json:"retrieved_at"`
	ValidForMinutes int          `json:"valid_for_minutes"`
	Confidence      string       `json:"confidence"`
	Places          []foundPlace `json:"places"`
}

func (t *tools) findPlaces(ctx context.Context, _ *mcp.CallToolRequest, in findInput) (*mcp.CallToolResult, findOutput, error) {
	limit := cmp.Or(in.Limit, defaultPlaces)
	if limit < 1 || limit > maxPlaces {
		return nil, findOutput{}, fmt.Errorf("limit %d is out of range: give 1 to %d", in.Limit, maxPlaces)
	}
	for _, kind := range in.Types {
		if !slices.Contains(placeTypes, kind) {
			return nil, findOutput{}, fmt.Errorf("unknown type %q: use %s", kind, strings.Join(placeTypes, ", "))
		}
	}
	var nearLat, nearLon float64
	if in.Near != "" {
		var ok bool
		if nearLat, nearLon, ok = parseLatLon(in.Near); !ok {
			return nil, findOutput{}, fmt.Errorf(`near %q is not a point: give "lat,lon", for example "51.5308,-0.1219"`, in.Near)
		}
	}
	wantDocks := slices.Contains(in.Types, bikeDock)
	var matches []ref.Resolution
	if !wantDocks || len(in.Types) > 1 {
		var err error
		if matches, err = ref.NewResolver(t.cfg.Client).Find(ctx, in.Query); err != nil {
			return nil, findOutput{}, fmt.Errorf("query: %w", err)
		}
	}
	places := []foundPlace{}
	for _, match := range matches {
		place := foundPlace{
			ID: match.Place.ID, Name: match.Place.Name, Type: placeType(match.Place),
			Modes: match.Place.Modes, Lat: match.Place.Lat, Lon: match.Place.Lon,
			Area: match.Place.Borough, Note: match.Note,
		}
		if len(in.Types) > 0 && !slices.Contains(in.Types, place.Type) {
			continue
		}
		places = append(places, place)
	}
	dockReading, dockData := tfl.WithFreshness(ctx)
	if wantDocks {
		docks, anchors, err := t.findDocks(dockReading, in.Query, matches)
		if err != nil {
			return nil, findOutput{}, err
		}
		places = append(places, docks...)
		matches = append(matches, anchors...)
	}
	if in.Near != "" {
		for i := range places {
			places[i].DistanceM = new(distanceM(nearLat, nearLon, places[i].Lat, places[i].Lon))
		}
	}
	if in.Near != "" {
		slices.SortStableFunc(places, func(a, b foundPlace) int { return cmp.Compare(*a.DistanceM, *b.DistanceM) })
	}
	places = places[:min(limit, len(places))]
	lines := t.addLines(ctx, places)
	// The answer is as old as the oldest data in it, and not live when any
	// of it was served after a backend failure.
	retrieved, confidence := t.cfg.Now(), placeConfidence
	read := []tfl.Response{lines}
	valid := placeValidMin
	if wantDocks {
		at, stale := dockData.Read()
		read = append(read, tfl.Response{RetrievedAt: at, Stale: stale})
		valid = dockValidMin
	}
	for _, match := range matches {
		read = append(read, tfl.Response{RetrievedAt: match.RetrievedAt, Stale: match.Stale})
	}
	for _, resp := range read {
		if !resp.RetrievedAt.IsZero() && resp.RetrievedAt.Before(retrieved) {
			retrieved = resp.RetrievedAt
		}
		if resp.Stale {
			confidence = plan.ConfidencePlanned
		}
	}
	return nil, findOutput{
		Attribution:     credit(false),
		RetrievedAt:     londonNow(retrieved),
		ValidForMinutes: valid,
		Confidence:      confidence,
		Places:          places,
	}, nil
}

// placeType names what a resolved place is. Stop search answers with ids
// only: hubs and rail station prefixes are stations, the rest are stops.
func placeType(p ref.Place) string {
	switch p.Kind {
	case "stop":
		for _, prefix := range []string{"HUB", "910", "930", "940"} {
			if strings.HasPrefix(p.ID, prefix) {
				return "station"
			}
		}
		return "stop"
	case "station", "postcode", "address", "coordinates":
		return p.Kind
	default:
		return "poi"
	}
}

// addLines fills the lines serving each listed station or stop from one
// batched record fetch, which it returns. Without the records the places
// are still useful, so a failure only leaves lines out.
func (t *tools) addLines(ctx context.Context, places []foundPlace) tfl.Response {
	var ids []string
	for _, place := range places {
		if place.ID != "" && (place.Type == "station" || place.Type == "stop") {
			ids = append(ids, place.ID)
		}
	}
	if len(ids) == 0 {
		return tfl.Response{}
	}
	resp, err := t.cfg.Client.Get(ctx, "/StopPoint/"+strings.Join(ids, ","))
	if err != nil {
		return tfl.Response{}
	}
	type record struct {
		ID    string `json:"id"`
		Lines []struct {
			ID string `json:"id"`
		} `json:"lines"`
	}
	var records []record
	if err := json.Unmarshal(resp.Body, &records); err != nil {
		// A single id answers with one object rather than a list.
		var one record
		if err := json.Unmarshal(resp.Body, &one); err != nil {
			return tfl.Response{}
		}
		records = []record{one}
	}
	for i := range places {
		at := slices.IndexFunc(records, func(found record) bool { return found.ID == places[i].ID })
		if at < 0 {
			continue
		}
		for _, line := range records[at].Lines {
			places[i].Lines = append(places[i].Lines, line.ID)
		}
	}
	return resp
}

// parseLatLon reads "lat,lon".
func parseLatLon(s string) (float64, float64, bool) {
	latText, lonText, found := strings.Cut(s, ",")
	lat, latErr := strconv.ParseFloat(strings.TrimSpace(latText), 64)
	lon, lonErr := strconv.ParseFloat(strings.TrimSpace(lonText), 64)
	if !found || latErr != nil || lonErr != nil || math.Abs(lat) > 90 || math.Abs(lon) > 180 {
		return 0, 0, false
	}
	return lat, lon, true
}

// distanceM is the distance in metres on a flat local grid, close enough
// to order places within a city.
func distanceM(aLat, aLon, bLat, bLon float64) int {
	const metresPerDegree = 111_195
	north := (bLat - aLat) * metresPerDegree
	east := (bLon - aLon) * metresPerDegree * math.Cos(aLat*math.Pi/180)
	return int(math.Round(math.Hypot(north, east)))
}
