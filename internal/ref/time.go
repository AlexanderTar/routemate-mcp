package ref

import (
	"fmt"
	"sync"
	"time"

	// Embedded zone data so no-offset times resolve to Europe/London even in
	// distroless images without system zoneinfo.
	_ "time/tzdata"
)

// londonOnce loads Europe/London a single time; the tzdata import above
// keeps this working where the host has no zoneinfo.
var londonOnce = sync.OnceValue(func() *time.Location {
	if loc, err := time.LoadLocation("Europe/London"); err == nil {
		return loc
	}
	return time.UTC
})

// London reports the Europe/London location the backend's local times are
// expressed in.
func London() *time.Location { return londonOnce() }

// localLayouts parses datetimes without an offset as London local time,
// with or without seconds.
var localLayouts = []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"}

// minuteOffsetLayout parses datetimes with an offset but no seconds.
const minuteOffsetLayout = "2006-01-02T15:04Z07:00"

// ParseQueryTime parses a tool time input: empty means now; a value with an
// offset is that instant; without one it is London local time.
func ParseQueryTime(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return now, nil
	}
	if instant, err := time.Parse(time.RFC3339, s); err == nil {
		return instant, nil
	}
	if instant, err := time.Parse(minuteOffsetLayout, s); err == nil {
		return instant, nil
	}
	for _, layout := range localLayouts {
		if local, err := time.ParseInLocation(layout, s, London()); err == nil {
			return local, nil
		}
	}
	return time.Time{}, fmt.Errorf("ref: time %q: want ISO 8601, no offset means London local", s)
}

// ParseLegTime parses a journey leg time, always London local.
func ParseLegTime(s string) (time.Time, error) {
	for _, layout := range localLayouts {
		if local, err := time.ParseInLocation(layout, s, London()); err == nil {
			return local, nil
		}
	}
	return time.Time{}, fmt.Errorf("ref: leg time %q: want ISO 8601 London local", s)
}

// ParseInstant parses a backend validity bound in RFC 3339.
func ParseInstant(s string) (time.Time, error) {
	instant, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("ref: instant %q: want RFC 3339: %w", s, err)
	}
	return instant, nil
}

// ParseSpan parses a fromDate/toDate validity pair into a Span.
func ParseSpan(from, to string) (Span, error) {
	start, err := ParseInstant(from)
	if err != nil {
		return Span{}, err
	}
	end, err := ParseInstant(to)
	if err != nil {
		return Span{}, err
	}
	return Span{Start: start, End: end}, nil
}

// RequestWindow is a normalised depart/arrive pair: both, either or neither.
type RequestWindow struct {
	Depart    time.Time
	Arrive    time.Time
	HasDepart bool
	HasArrive bool
}

// NormaliseWindow applies the depart/arrive rule: depart only plans
// departing then, arrive only plans arriving by then, both plans arriving by
// the arrive time for departures after the depart time, and neither means
// now. An arrive time before the depart time is an error.
func NormaliseWindow(depart, arrive string, now time.Time) (RequestWindow, error) {
	var window RequestWindow
	if depart != "" {
		parsed, err := ParseQueryTime(depart, now)
		if err != nil {
			return RequestWindow{}, err
		}
		window.Depart, window.HasDepart = parsed, true
	}
	if arrive != "" {
		parsed, err := ParseQueryTime(arrive, now)
		if err != nil {
			return RequestWindow{}, err
		}
		window.Arrive, window.HasArrive = parsed, true
	}
	if !window.HasDepart && !window.HasArrive {
		window.Depart, window.HasDepart = now, true
	}
	if window.HasDepart && window.HasArrive && window.Arrive.Before(window.Depart) {
		return RequestWindow{}, fmt.Errorf("ref: arrive_by %q is before depart_at %q", arrive, depart)
	}
	return window, nil
}

// Span is a validity window: two instants. An issue applies to a leg when
// its window overlaps the time the traveller is on that leg, comparing
// instants so summer time is handled; any isNow flag is ignored by
// construction, since only the dates are kept.
type Span struct {
	Start time.Time
	End   time.Time
}

// Overlaps reports whether the span covers any of the leg [start, end].
func (s Span) Overlaps(start, end time.Time) bool {
	return !s.Start.After(end) && !start.After(s.End)
}

// Contains reports whether the span covers t.
func (s Span) Contains(t time.Time) bool {
	return s.Overlaps(t, t)
}
