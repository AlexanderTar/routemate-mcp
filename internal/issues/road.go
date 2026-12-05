package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// LatLon is one point in latitude, longitude order.
type LatLon struct {
	Lat float64
	Lon float64
}

// LonLat builds a LatLon from backend order: longitude first.
func LonLat(lon, lat float64) LatLon {
	return LatLon{Lat: lat, Lon: lon}
}

// RoadSegment is one street segment with its own closure flag.
type RoadSegment struct {
	Name   string
	Closed bool
	Points []LatLon
}

// RoadDisruption is one road disruption with its location, window and
// optional recurring slots.
type RoadDisruption struct {
	ID        string
	Point     LatLon
	HasPoint  bool
	Segments  []RoadSegment
	Location  string
	Comments  string
	Validity  ref.Span
	Recurring []ref.Span
}

// roadMatchMeters is how close a disruption must be to a leg polyline to
// flag the leg.
const roadMatchMeters float64 = 25

// ParseLegPath parses a leg polyline: JSON [[lat, lon], ...] in leg order.
func ParseLegPath(s string) ([]LatLon, error) {
	var pairs [][]float64
	if err := json.Unmarshal([]byte(s), &pairs); err != nil {
		return nil, fmt.Errorf("issues: leg path: %w", err)
	}
	path := make([]LatLon, 0, len(pairs))
	for _, pair := range pairs {
		if len(pair) != 2 {
			return nil, fmt.Errorf("issues: leg path: want [lat, lon] pairs")
		}
		path = append(path, LatLon{Lat: pair[0], Lon: pair[1]})
	}
	if len(path) == 0 {
		return nil, fmt.Errorf("issues: leg path: no points")
	}
	return path, nil
}

// parseLonLatPoint parses one backend point: JSON [lon, lat].
func parseLonLatPoint(s string) (LatLon, error) {
	var pair []float64
	if err := json.Unmarshal([]byte(s), &pair); err != nil {
		return LatLon{}, err
	}
	if len(pair) != 2 {
		return LatLon{}, fmt.Errorf("want [lon, lat]")
	}
	return LonLat(pair[0], pair[1]), nil
}

// parseLonLatPath parses a backend line string: JSON [[lon, lat], ...].
func parseLonLatPath(s string) ([]LatLon, error) {
	var pairs [][]float64
	if err := json.Unmarshal([]byte(s), &pairs); err != nil {
		return nil, err
	}
	points := make([]LatLon, 0, len(pairs))
	for _, pair := range pairs {
		if len(pair) != 2 {
			return nil, fmt.Errorf("want [lon, lat] pairs")
		}
		points = append(points, LonLat(pair[0], pair[1]))
	}
	if len(points) == 0 {
		return nil, fmt.Errorf("no points")
	}
	return points, nil
}

// earthRadiusMeters converts degrees to meters on an equirectangular
// projection, close enough for 25 m checks.
const earthRadiusMeters = 6371000

// toMeters projects p onto a flat plane around origin.
func toMeters(origin, p LatLon) (x, y float64) {
	latRad := origin.Lat * math.Pi / 180
	x = (p.Lon - origin.Lon) * math.Pi / 180 * earthRadiusMeters * math.Cos(latRad)
	y = (p.Lat - origin.Lat) * math.Pi / 180 * earthRadiusMeters
	return x, y
}

// pointSegMeters returns the distance from p to the segment ab.
func pointSegMeters(p, a, b LatLon) float64 {
	px, py := toMeters(a, p)
	bx, by := toMeters(a, b)
	lengthSq := bx*bx + by*by
	if lengthSq == 0 {
		return math.Hypot(px, py)
	}
	t := max(0, min(1, (px*bx+py*by)/lengthSq))
	return math.Hypot(px-t*bx, py-t*by)
}

// segSegMeters returns the distance between the segments p1p2 and p3p4.
func segSegMeters(p1, p2, p3, p4 LatLon) float64 {
	if segmentsCross(p1, p2, p3, p4) {
		return 0
	}
	return min(
		pointSegMeters(p1, p3, p4),
		pointSegMeters(p2, p3, p4),
		pointSegMeters(p3, p1, p2),
		pointSegMeters(p4, p1, p2),
	)
}

// segmentsCross reports whether the segments intersect on their flat
// projection.
func segmentsCross(p1, p2, p3, p4 LatLon) bool {
	// Orientation tests on the projected plane.
	orient := func(a, b, c [2]float64) float64 {
		return (b[0]-a[0])*(c[1]-a[1]) - (b[1]-a[1])*(c[0]-a[0])
	}
	x1, y1 := toMeters(p1, p1)
	x2, y2 := toMeters(p1, p2)
	x3, y3 := toMeters(p1, p3)
	x4, y4 := toMeters(p1, p4)
	o1, o2, o3, o4 := orient([2]float64{x1, y1}, [2]float64{x2, y2}, [2]float64{x3, y3}),
		orient([2]float64{x1, y1}, [2]float64{x2, y2}, [2]float64{x4, y4}),
		orient([2]float64{x3, y3}, [2]float64{x4, y4}, [2]float64{x1, y1}),
		orient([2]float64{x3, y3}, [2]float64{x4, y4}, [2]float64{x2, y2})
	return (o1 > 0) != (o2 > 0) && (o3 > 0) != (o4 > 0)
}

// pathBBox returns the path's bounding box expanded by the match distance.
func pathBBox(path []LatLon) (minLat, maxLat, minLon, maxLon float64) {
	minLat, maxLat = path[0].Lat, path[0].Lat
	minLon, maxLon = path[0].Lon, path[0].Lon
	for _, p := range path[1:] {
		minLat = min(minLat, p.Lat)
		maxLat = max(maxLat, p.Lat)
		minLon = min(minLon, p.Lon)
		maxLon = max(maxLon, p.Lon)
	}
	dLat := roadMatchMeters / 111195
	dLon := roadMatchMeters / (111195 * max(0.2, math.Cos(minLat*math.Pi/180)))
	return minLat - dLat, maxLat + dLat, minLon - dLon, maxLon + dLon
}

// nearPath reports whether p lies within the match distance of the path,
// after a bounding-box pre-filter.
func nearPath(p LatLon, path []LatLon, box [4]float64) bool {
	if p.Lat < box[0] || p.Lat > box[1] || p.Lon < box[2] || p.Lon > box[3] {
		return false
	}
	if len(path) == 1 {
		px, py := toMeters(path[0], p)
		return math.Hypot(px, py) <= roadMatchMeters
	}
	for i := range len(path) - 1 {
		if pointSegMeters(p, path[i], path[i+1]) <= roadMatchMeters {
			return true
		}
	}
	return false
}

// segNearPath reports whether any part of the segment lies within the match
// distance of the path.
func segNearPath(seg []LatLon, path []LatLon, box [4]float64) bool {
	if len(seg) == 0 || len(path) == 0 {
		return false
	}
	// Bounding-box pre-filter on the segment's own box.
	sMinLat, sMaxLat := seg[0].Lat, seg[0].Lat
	sMinLon, sMaxLon := seg[0].Lon, seg[0].Lon
	for _, p := range seg[1:] {
		sMinLat = min(sMinLat, p.Lat)
		sMaxLat = max(sMaxLat, p.Lat)
		sMinLon = min(sMinLon, p.Lon)
		sMaxLon = max(sMaxLon, p.Lon)
	}
	if sMaxLat < box[0] || sMinLat > box[1] || sMaxLon < box[2] || sMinLon > box[3] {
		return false
	}
	if len(seg) == 1 {
		return nearPath(seg[0], path, box)
	}
	if len(path) == 1 {
		// The candidate box is the segment's own: widen it by the match
		// distance like any path box, or a path point just outside the
		// tight box is wrongly rejected before the distance check.
		sMinLat, sMaxLat, sMinLon, sMaxLon := pathBBox(seg)
		return nearPath(path[0], seg, [4]float64{sMinLat, sMaxLat, sMinLon, sMaxLon})
	}
	for i := range len(seg) - 1 {
		for j := range len(path) - 1 {
			if segSegMeters(seg[i], seg[i+1], path[j], path[j+1]) <= roadMatchMeters {
				return true
			}
		}
	}
	return false
}

// FetchRoadDisruptions returns the current road disruptions.
func FetchRoadDisruptions(ctx context.Context, client *tfl.Client) ([]RoadDisruption, error) {
	resp, err := client.Get(ctx, "/Road/all/Disruption")
	if err != nil {
		return nil, fmt.Errorf("issues: road disruptions: %w", err)
	}
	return parseRoadDisruptions(resp.Body)
}

// roadPayload mirrors the backend's road disruption shape; only the fields
// the join reads are kept. The backend stores points and line strings in
// lon,lat order while leg polylines are lat,lon.
type roadPayload struct {
	ID        string `json:"id"`
	Point     string `json:"point"`
	Geography *struct {
		Coordinates []float64 `json:"coordinates"`
	} `json:"geography"`
	Comments   string `json:"comments"`
	Location   string `json:"location"`
	Start      string `json:"startDateTime"`
	End        string `json:"endDateTime"`
	HasClosure bool   `json:"hasClosures"`
	Streets    []struct {
		Name     string `json:"name"`
		Closure  string `json:"closure"`
		Segments []struct {
			LineString string `json:"lineString"`
		} `json:"segments"`
	} `json:"streets"`
	Recurring []struct {
		Start string `json:"startTime"`
		End   string `json:"endTime"`
	} `json:"recurringSchedules"`
}

func parseRoadDisruptions(body []byte) ([]RoadDisruption, error) {
	var items []roadPayload
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("issues: road disruptions: %w", err)
	}
	var out []RoadDisruption
	for _, item := range items {
		if item.ID == "" {
			continue
		}
		span, err := ref.ParseSpan(item.Start, item.End)
		if err != nil {
			continue
		}
		disruption := RoadDisruption{
			ID:       item.ID,
			Location: item.Location,
			Comments: item.Comments,
			Validity: span,
		}
		if point, err := parseLonLatPoint(item.Point); err == nil {
			disruption.Point, disruption.HasPoint = point, true
		} else if item.Geography != nil && len(item.Geography.Coordinates) == 2 {
			disruption.Point = LonLat(item.Geography.Coordinates[0], item.Geography.Coordinates[1])
			disruption.HasPoint = true
		}
		// hasClosures is always false in the feed; each street carries its
		// own closure flag instead.
		for _, street := range item.Streets {
			for _, segment := range street.Segments {
				points, err := parseLonLatPath(segment.LineString)
				if err != nil {
					continue
				}
				disruption.Segments = append(disruption.Segments, RoadSegment{
					Name:   street.Name,
					Closed: strings.EqualFold(street.Closure, "Closed"),
					Points: points,
				})
			}
		}
		for _, slot := range item.Recurring {
			slotSpan, err := ref.ParseSpan(slot.Start, slot.End)
			if err != nil {
				continue
			}
			disruption.Recurring = append(disruption.Recurring, slotSpan)
		}
		out = append(out, disruption)
	}
	return out, nil
}

// matchingSpan returns the window covering the leg: the top-level window
// when it does, else the first recurring slot that does. The top-level
// window is only the current slot, so works with recurring schedules apply
// when it or any of their slots does.
func (d RoadDisruption) matchingSpan(start, end time.Time) (ref.Span, bool) {
	if d.Validity.Overlaps(start, end) {
		return d.Validity, true
	}
	for _, slot := range d.Recurring {
		if slot.Overlaps(start, end) {
			return slot, true
		}
	}
	return ref.Span{}, false
}

// JoinRoadWorks attaches road disruptions to the leg: the disruption must
// cover the time on the leg, and its point or one of its closed street
// segments must lie within 25 m of the leg polyline. Open streets still
// carry traffic, so only closures block the leg; the reported point always
// matches as the incident location.
func JoinRoadWorks(leg Leg, path []LatLon, disruptions []RoadDisruption) []Issue {
	if len(path) == 0 {
		return nil
	}
	minLat, maxLat, minLon, maxLon := pathBBox(path)
	box := [4]float64{minLat, maxLat, minLon, maxLon}
	var out []Issue
	for _, disruption := range disruptions {
		span, ok := disruption.matchingSpan(leg.Start, leg.End)
		if !ok {
			continue
		}
		place, severity, matched := "", SeverityMinor, false
		if disruption.HasPoint && nearPath(disruption.Point, path, box) {
			place, matched = disruption.Location, true
		}
		for _, seg := range disruption.Segments {
			if !seg.Closed {
				continue
			}
			if segNearPath(seg.Points, path, box) {
				place, severity, matched = seg.Name, SeverityMajor, true
				break
			}
		}
		if !matched {
			continue
		}
		out = append(out, Issue{
			Severity: severity,
			Kind:     KindRoadWorks,
			Text:     disruption.Comments,
			Line:     leg.Line,
			Place:    place,
			Validity: span,
		})
	}
	return out
}
