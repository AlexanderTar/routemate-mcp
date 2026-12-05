package issues

import (
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// Severity is our own scale: the backend's numbers are unordered, so every
// join maps them onto these four.
type Severity string

// Issue severities, worst first.
const (
	SeverityBlocking Severity = "blocking"
	SeverityMajor    Severity = "major"
	SeverityMinor    Severity = "minor"
	SeverityInfo     Severity = "info"
)

// Kind names the feed an issue came from.
type Kind string

// Issue kinds.
const (
	KindLineStatus     Kind = "line_status"
	KindPlannedWork    Kind = "planned_work"
	KindBusDiversion   Kind = "bus_diversion"
	KindBusStopClosure Kind = "bus_stop_closure"
	KindStationClosure Kind = "station_closure"
	KindLiftOutage     Kind = "lift_outage"
	KindRoadWorks      Kind = "road_works"
	KindCrowding       Kind = "crowding"
)

// Issue is one problem attached to a leg: our severity plus the backend's
// own text, what it affects, where, and for how long.
type Issue struct {
	Severity Severity
	Kind     Kind
	Text     string
	Line     string
	Place    string
	Validity ref.Span
}

// Leg is the join key for a journey leg: the line it rides, the planner's
// capitalised direction, every stop NaPTAN on the leg, and the time the
// traveller is on it.
type Leg struct {
	Line      string
	Direction string
	Stops     []string
	Start     time.Time
	End       time.Time
}
