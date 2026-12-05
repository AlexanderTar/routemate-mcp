package ref

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"strconv"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// BikeDock is one cycle hire docking station and what it holds now.
type BikeDock struct {
	ID   string
	Name string
	Lat  float64
	Lon  float64
	// Bikes includes the e-bikes.
	Bikes      int
	EBikes     int
	EmptyDocks int
}

// FetchBikeDocks returns every dock in use: removed, uninstalled and locked
// ones are left out.
func FetchBikeDocks(ctx context.Context, client *tfl.Client) ([]BikeDock, error) {
	resp, err := client.Get(ctx, "/BikePoint")
	if err != nil {
		return nil, fmt.Errorf("ref: bike docks: %w", err)
	}
	var points []struct {
		ID         string  `json:"id"`
		Name       string  `json:"commonName"`
		Lat        float64 `json:"lat"`
		Lon        float64 `json:"lon"`
		Properties []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"additionalProperties"`
	}
	if err := json.Unmarshal(resp.Body, &points); err != nil {
		return nil, fmt.Errorf("ref: bike docks: %w", err)
	}
	out := make([]BikeDock, 0, len(points))
	for _, point := range points {
		values := map[string]string{}
		for _, property := range point.Properties {
			values[property.Key] = property.Value
		}
		bikes, bikesErr := strconv.Atoi(values["NbBikes"])
		empty, emptyErr := strconv.Atoi(values["NbEmptyDocks"])
		if values["Installed"] == "false" || values["Locked"] == "true" || bikesErr != nil || emptyErr != nil {
			continue
		}
		// Older docks may not report e-bikes at all.
		eBikes, err := strconv.Atoi(values["NbEBikes"])
		if err != nil {
			eBikes = 0
		}
		out = append(out, BikeDock{
			ID: point.ID, Name: point.Name, Lat: point.Lat, Lon: point.Lon,
			Bikes: bikes, EBikes: eBikes, EmptyDocks: empty,
		})
	}
	return out, nil
}
