package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Departure is one live departure: the line, where it is headed, the
// platform or stop letter, and when it is expected. Towards is often empty
// outside the tube and buses, where only Destination is given.
type Departure struct {
	Line        string
	Towards     string
	Destination string
	Platform    string
	Direction   string
	Expected    time.Time
}

// FetchLineArrivals returns upcoming departures for a line at a station,
// earliest first. The planner capitalises leg directions while the backend
// lower-cases them, so the direction is folded before the call and matched
// the same way on the way back.
func FetchLineArrivals(ctx context.Context, client *tfl.Client, lineID, station, direction string, from time.Time) ([]Departure, error) {
	lowered := strings.ToLower(direction)
	resp, err := client.Get(ctx, "/Line/"+url.PathEscape(lineID)+"/Arrivals/"+url.PathEscape(station)+"?direction="+url.QueryEscape(lowered))
	if err != nil {
		return nil, fmt.Errorf("issues: line arrivals: %w", err)
	}
	deps, err := parseDepartures(resp.Body)
	if err != nil {
		return nil, err
	}
	return keepFrom(filterDirection(deps, lowered), from), nil
}

// FetchStopArrivals returns upcoming departures at a stop, earliest first.
func FetchStopArrivals(ctx context.Context, client *tfl.Client, stopID string, from time.Time) ([]Departure, error) {
	resp, err := client.Get(ctx, "/StopPoint/"+url.PathEscape(stopID)+"/Arrivals")
	if err != nil {
		return nil, fmt.Errorf("issues: stop arrivals: %w", err)
	}
	deps, err := parseDepartures(resp.Body)
	if err != nil {
		return nil, err
	}
	return keepFrom(deps, from), nil
}

// FilterDepartures keeps departures for a line running the leg's way,
// earliest first. The leg direction is capitalised; the comparison folds
// it to the backend's lower case.
func FilterDepartures(deps []Departure, lineID, direction string) []Departure {
	lowered := strings.ToLower(direction)
	var out []Departure
	for _, dep := range deps {
		if !strings.EqualFold(dep.Line, lineID) {
			continue
		}
		if lowered != "" && !strings.EqualFold(dep.Direction, lowered) {
			continue
		}
		out = append(out, dep)
	}
	slices.SortFunc(out, func(a, b Departure) int { return a.Expected.Compare(b.Expected) })
	return out
}

// predictionPayload mirrors the backend prediction fields the fetcher reads.
type predictionPayload struct {
	LineID          string `json:"lineId"`
	Towards         string `json:"towards"`
	DestinationName string `json:"destinationName"`
	PlatformName    string `json:"platformName"`
	Direction       string `json:"direction"`
	ExpectedArrival string `json:"expectedArrival"`
}

func parseDepartures(body []byte) ([]Departure, error) {
	var items []predictionPayload
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("issues: arrivals: %w", err)
	}
	var out []Departure
	for _, item := range items {
		expected, err := time.Parse(time.RFC3339, item.ExpectedArrival)
		if err != nil {
			continue
		}
		out = append(out, Departure{
			Line:        item.LineID,
			Towards:     item.Towards,
			Destination: item.DestinationName,
			Platform:    item.PlatformName,
			Direction:   item.Direction,
			Expected:    expected,
		})
	}
	slices.SortFunc(out, func(a, b Departure) int { return a.Expected.Compare(b.Expected) })
	return out, nil
}

// filterDirection keeps departures running one way, case-insensitively.
// An empty direction keeps everything.
func filterDirection(deps []Departure, direction string) []Departure {
	if direction == "" {
		return deps
	}
	var out []Departure
	for _, dep := range deps {
		if strings.EqualFold(dep.Direction, direction) {
			out = append(out, dep)
		}
	}
	return out
}

// keepFrom drops departures already gone by the time the traveller reaches
// the platform.
func keepFrom(deps []Departure, from time.Time) []Departure {
	var out []Departure
	for _, dep := range deps {
		if !dep.Expected.Before(from) {
			out = append(out, dep)
		}
	}
	return out
}
