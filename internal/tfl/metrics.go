package tfl

import (
	"maps"
	"sync"
)

// stats holds the client's mutable counters.
type stats struct {
	mu        sync.Mutex
	calls     map[string]int
	callers   map[string]int
	hits      int
	throttles int
	refusals  int
}

func newStats() *stats {
	return &stats{calls: make(map[string]int), callers: make(map[string]int)}
}

func (s *stats) addCall(class, caller string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[class]++
	s.callers[caller]++
}

func (s *stats) addHit() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hits++
}

func (s *stats) addThrottle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.throttles++
}

func (s *stats) addRefusal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals++
}

// Metrics is a snapshot of client counters.
type Metrics struct {
	// Calls counts upstream calls by endpoint class.
	Calls map[string]int
	// Hits counts cache hits served without an upstream call.
	Hits int
	// Throttles counts backend 420/429 responses seen.
	Throttles int
	// Refusals counts upstream calls the gate turned down.
	Refusals int
}

// Metrics returns a snapshot of the client's counters.
func (c *Client) Metrics() Metrics {
	c.stats.mu.Lock()
	defer c.stats.mu.Unlock()
	return Metrics{
		Calls:     maps.Clone(c.stats.calls),
		Hits:      c.stats.hits,
		Throttles: c.stats.throttles,
		Refusals:  c.stats.refusals,
	}
}

// CallerCounts returns upstream calls per caller id.
func (c *Client) CallerCounts() map[string]int {
	c.stats.mu.Lock()
	defer c.stats.mu.Unlock()
	return maps.Clone(c.stats.callers)
}
