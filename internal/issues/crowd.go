package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Typical is one station's weekly crowding profile: quarter-hour values per
// weekday.
type Typical struct {
	Naptan string
	Found  bool
	Bands  map[string][96]float64
}

// crowdDay mirrors one day of the typical profile.
type crowdDay struct {
	Day   string `json:"dayOfWeek"`
	Bands []struct {
		Band  string  `json:"timeBand"`
		Value float64 `json:"percentageOfBaseLine"`
	} `json:"timeBands"`
}

// FetchTypical returns the station's typical crowding profile.
func FetchTypical(ctx context.Context, client *tfl.Client, naptan string) (*Typical, error) {
	resp, err := client.Get(ctx, "/Crowding/"+url.PathEscape(naptan))
	if err != nil {
		return nil, fmt.Errorf("issues: typical crowding: %w", err)
	}
	return parseTypical(resp.Body)
}

func parseTypical(body []byte) (*Typical, error) {
	var payload struct {
		Naptan string     `json:"naptan"`
		Found  bool       `json:"isFound"`
		Days   []crowdDay `json:"daysOfWeek"`
		crowdDay
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("issues: typical crowding: %w", err)
	}
	days := payload.Days
	if len(days) == 0 && len(payload.Bands) > 0 {
		days = []crowdDay{payload.crowdDay}
	}
	typ := &Typical{Naptan: payload.Naptan, Found: payload.Found, Bands: map[string][96]float64{}}
	for _, day := range days {
		if day.Day == "" {
			continue
		}
		bands := typ.Bands[day.Day]
		for _, band := range day.Bands {
			index, ok := bandIndex(band.Band)
			if !ok {
				continue
			}
			bands[index] = band.Value
		}
		typ.Bands[day.Day] = bands
	}
	return typ, nil
}

// bandIndex maps a "HH:MM-HH:MM" band onto its quarter-hour index.
func bandIndex(band string) (int, bool) {
	start, _, ok := strings.Cut(band, "-")
	if !ok {
		return 0, false
	}
	var hour, minute int
	if _, err := fmt.Sscanf(start, "%d:%d", &hour, &minute); err != nil {
		return 0, false
	}
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, false
	}
	return (hour*60 + minute) / 15, true
}

// weekdayCode maps a weekday onto the backend's day codes.
func weekdayCode(day time.Weekday) string {
	return []string{"SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"}[day]
}

// TypicalAt returns the typical crowding for the weekday and quarter-hour
// of at, in London time.
func TypicalAt(typ *Typical, at time.Time) (float64, bool) {
	if typ == nil || !typ.Found {
		return 0, false
	}
	local := at.In(ref.London())
	bands, ok := typ.Bands[weekdayCode(local.Weekday())]
	if !ok {
		return 0, false
	}
	index := (local.Hour()*60 + local.Minute()) / 15
	if index < 0 || index > 95 {
		return 0, false
	}
	return bands[index], true
}

// crowdLiveTTL bounds how long a live reading is reused.
const crowdLiveTTL = 5 * time.Minute

// liveReading is one cached live crowding answer, with the age of the
// backend answer it came from.
type liveReading struct {
	at    time.Time
	from  tfl.Response
	value float64
	ok    bool
}

// CrowdCache serves live crowding readings, caching each station for five
// minutes. The backend marks its readings no-store; they are already
// minutes old when fetched, so the server refetches only for boarding and
// change stations near departure.
type CrowdCache struct {
	client *tfl.Client
	clock  tfl.Clock

	mu      sync.Mutex
	entries map[string]liveReading
}

// NewCrowdCache returns a live crowding cache over client with clock.
func NewCrowdCache(client *tfl.Client, clock tfl.Clock) *CrowdCache {
	return &CrowdCache{client: client, clock: clock, entries: map[string]liveReading{}}
}

// Live returns the station's live crowding, cached for five minutes. The
// second value reports whether a reading is available at all.
func (c *CrowdCache) Live(ctx context.Context, naptan string) (float64, bool, error) {
	now := c.clock.Now()
	c.mu.Lock()
	if reading, ok := c.entries[naptan]; ok && now.Sub(reading.at) < crowdLiveTTL {
		c.mu.Unlock()
		tfl.Note(ctx, "/Crowding/"+url.PathEscape(naptan)+"/Live", reading.from)
		return reading.value, reading.ok, nil
	}
	c.mu.Unlock()

	resp, err := c.client.Get(ctx, "/Crowding/"+url.PathEscape(naptan)+"/Live")
	if err != nil {
		return 0, false, fmt.Errorf("issues: live crowding: %w", err)
	}
	var payload struct {
		Available bool    `json:"dataAvailable"`
		Value     float64 `json:"percentageOfBaseline"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return 0, false, fmt.Errorf("issues: live crowding: %w", err)
	}
	c.mu.Lock()
	from := tfl.Response{RetrievedAt: resp.RetrievedAt, Stale: resp.Stale}
	c.entries[naptan] = liveReading{at: now, from: from, value: payload.Value, ok: payload.Available}
	c.mu.Unlock()
	return payload.Value, payload.Available, nil
}

// crowdSeverity maps a crowding level onto our scale: busy is minor, quiet
// is informational. Crowding never blocks the trip on its own.
func crowdSeverity(value float64) Severity {
	if value >= 0.4 {
		return SeverityMinor
	}
	return SeverityInfo
}

// StationStop names one crowding station: the id for feed lookups and the
// human name for issue text.
type StationStop struct {
	ID   string
	Name string
}

// display names the station for issue text, falling back to the id when no
// name is known.
func (s StationStop) display() string {
	if s.Name != "" {
		return s.Name
	}
	return s.ID
}

// JoinCrowding attaches crowding to the leg for its boarding and change
// stations: legs starting within the hour use the live reading, later legs
// use the typical profile for the weekday and quarter-hour. A station with
// neither reading contributes no issue.
func JoinCrowding(ctx context.Context, leg Leg, stations []StationStop, typical map[string]*Typical, cache *CrowdCache, now time.Time) []Issue {
	live := !leg.Start.Before(now) && leg.Start.Before(now.Add(time.Hour))
	seen := map[string]bool{}
	var out []Issue
	for _, station := range stations {
		if seen[station.ID] {
			continue
		}
		seen[station.ID] = true
		if live && cache != nil {
			if value, ok, err := cache.Live(ctx, station.ID); err == nil && ok {
				out = append(out, Issue{
					Severity: crowdSeverity(value),
					Kind:     KindCrowding,
					Text:     fmt.Sprintf("Crowding at %s is %d%% of baseline (live reading).", station.display(), int(value*100+0.5)),
					Line:     leg.Line,
					Place:    station.ID,
				})
				continue
			}
		}
		if value, ok := TypicalAt(typical[station.ID], leg.Start); ok {
			local := leg.Start.In(ref.London())
			out = append(out, Issue{
				Severity: crowdSeverity(value),
				Kind:     KindCrowding,
				Text: fmt.Sprintf("Crowding at %s is typically %d%% of baseline around %s.",
					station.display(), int(value*100+0.5), local.Format("15:04")),
				Line:  leg.Line,
				Place: station.ID,
			})
		}
	}
	return out
}
