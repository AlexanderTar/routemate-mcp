package tfl

import (
	"context"
	"sync"
	"time"
)

// Freshness gathers how old the backend answers behind one result are, so
// that result can be dated by its data rather than by the call.
type Freshness struct {
	mu sync.Mutex
	// liveOnly dates the result by the live feeds alone: reference
	// answers still mark it stale when served after a backend failure,
	// but never move its date.
	liveOnly bool
	oldest   time.Time
	stale    bool
}

type freshnessKey struct{}

// WithFreshness returns a context under which every answer Get returns is
// noted in the returned Freshness.
func WithFreshness(ctx context.Context) (context.Context, *Freshness) {
	f := &Freshness{}
	return context.WithValue(ctx, freshnessKey{}, f), f
}

// WithLiveFreshness returns a context under which only live-feed answers
// date the returned Freshness. Reference answers (StopPoint places,
// station data, route sequences) still mark it stale when served after a
// backend failure, but never move its date, so a healthy answer an hour
// after an earlier one is dated now.
func WithLiveFreshness(ctx context.Context) (context.Context, *Freshness) {
	f := &Freshness{liveOnly: true}
	return context.WithValue(ctx, freshnessKey{}, f), f
}

// livePath reports whether answers from path date a live-only result:
// every feed except reference data. Reference answers (StopPoint places,
// station data, route sequences) still mark the result stale when served
// after a backend failure, but never move its date.
func livePath(path string) bool {
	return classify(path).class != "reference"
}

// Note records an answer used under ctx. Get does this itself; a cache
// above the client calls it when it serves an answer again. Under a
// live-only context a reference answer leaves the date alone.
func Note(ctx context.Context, path string, r Response) {
	f, ok := ctx.Value(freshnessKey{}).(*Freshness)
	if !ok {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.liveOnly || livePath(path) {
		if !r.RetrievedAt.IsZero() && (f.oldest.IsZero() || r.RetrievedAt.Before(f.oldest)) {
			f.oldest = r.RetrievedAt
		}
	}
	f.stale = f.stale || r.Stale
}

// Read returns when the oldest noted answer was retrieved (zero when none
// was noted) and whether any was served stale after a backend failure.
func (f *Freshness) Read() (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.oldest, f.stale
}
