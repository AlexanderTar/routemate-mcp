package mcpserver

import (
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/plan"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// credit is the attribution for one response: rail legs add the National
// Rail line.
func credit(nationalRail bool) string {
	if nationalRail {
		return attribution + nationalRailCredit
	}
	return attribution
}

// envelope is what every tool response carries about its data.
type envelope struct {
	Attribution     string `json:"attribution"`
	RetrievedAt     string `json:"retrieved_at"`
	ValidForMinutes int    `json:"valid_for_minutes"`
	Confidence      string `json:"confidence"`
}

// envelopeFor dates a response by the oldest data it used. Data served
// after a backend failure is not called live.
func (t *tools) envelopeFor(used *tfl.Freshness, confidence string, validMinutes int, nationalRail bool) envelope {
	retrieved, stale := used.Read()
	if retrieved.IsZero() {
		retrieved = t.cfg.Now()
	}
	if stale && confidence == plan.ConfidenceLive {
		confidence = plan.ConfidencePlanned
	}
	return envelope{
		Attribution:     credit(nationalRail),
		RetrievedAt:     londonNow(retrieved),
		ValidForMinutes: validMinutes,
		Confidence:      confidence,
	}
}

// londonNow formats an instant as London time with a numeric offset.
func londonNow(t time.Time) string {
	return t.In(ref.London()).Format("2006-01-02T15:04:05-07:00")
}

// The confidence of a place lookup, and how long it holds: stations and
// postcodes change rarely.
const (
	placeConfidence = plan.ConfidenceLive
	placeValidMin   = 24 * 60
)

// clock adapts the configured time source to the station data loader.
type clock func() time.Time

func (c clock) Now() time.Time                         { return c() }
func (c clock) After(d time.Duration) <-chan time.Time { return time.After(d) }
