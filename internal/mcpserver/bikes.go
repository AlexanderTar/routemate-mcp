package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

const (
	bikeDock = "bike_dock"
	// dockValidMin is how long dock counts are worth reading.
	dockValidMin = 1
	// dockRadiusM is how far a dock may be from a place and still be "near".
	dockRadiusM = 1000
)

// findDocks matches bike docks by id or name; a point or any other place
// finds the docks around it, nearest first. It returns the place lookups it
// had to make, which date the answer too.
func (t *tools) findDocks(ctx context.Context, query string, matches []ref.Resolution) ([]foundPlace, []ref.Resolution, error) {
	all, err := ref.FetchBikeDocks(ctx, t.cfg.Client)
	if err != nil {
		return nil, nil, errors.New("bike dock availability is unavailable: retry in a minute")
	}
	query = strings.TrimSpace(query)
	lat, lon, isPoint := parseLatLon(query)
	var looked []ref.Resolution
	if !isPoint {
		var named []foundPlace
		for _, dock := range all {
			if strings.EqualFold(dock.ID, query) || query != "" && strings.Contains(strings.ToLower(dock.Name), strings.ToLower(query)) {
				named = append(named, dockPlace(dock))
			}
		}
		if len(named) > 0 {
			return named, nil, nil
		}
		if len(matches) == 0 {
			// Resolve, not Find: its candidates for an unclear name are
			// not a place to list docks around.
			one, err := ref.NewResolver(t.cfg.Client).Resolve(ctx, query)
			if err != nil {
				return nil, nil, fmt.Errorf("query: %w", err)
			}
			matches = []ref.Resolution{one}
			looked = matches
		}
		lat, lon = matches[0].Place.Lat, matches[0].Place.Lon
	}
	var near []foundPlace
	for _, dock := range all {
		if away := distanceM(lat, lon, dock.Lat, dock.Lon); away <= dockRadiusM {
			place := dockPlace(dock)
			place.DistanceM = &away
			near = append(near, place)
		}
	}
	slices.SortFunc(near, func(a, b foundPlace) int { return cmp.Compare(*a.DistanceM, *b.DistanceM) })
	return near, looked, nil
}

func dockPlace(dock ref.BikeDock) foundPlace {
	return foundPlace{
		ID: dock.ID, Name: dock.Name, Type: bikeDock, Lat: dock.Lat, Lon: dock.Lon,
		Bikes: &dock.Bikes, EBikes: &dock.EBikes, EmptyDocks: &dock.EmptyDocks,
	}
}
