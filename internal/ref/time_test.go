package ref_test

import (
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

func mustLeg(t *testing.T, s string) time.Time {
	t.Helper()
	leg, err := ref.ParseLegTime(s)
	if err != nil {
		t.Fatalf("ParseLegTime(%q): %v", s, err)
	}
	return leg
}

func mustSpan(t *testing.T, from, to string) ref.Span {
	t.Helper()
	span, err := ref.ParseSpan(from, to)
	if err != nil {
		t.Fatalf("ParseSpan(%q, %q): %v", from, to, err)
	}
	return span
}

func TestParseQueryTime(t *testing.T) {
	now := time.Date(2026, 12, 3, 11, 20, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		input string
		want  time.Time
	}{
		{"summer time without offset is BST", "2026-07-01T08:00:00",
			time.Date(2026, 7, 1, 7, 0, 0, 0, time.UTC)},
		{"winter without offset is GMT", "2026-12-25T12:00:00",
			time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)},
		{"offset wins over London", "2026-07-01T08:00:00+01:00",
			time.Date(2026, 7, 1, 7, 0, 0, 0, time.UTC)},
		{"utc designator", "2026-12-03T11:19:00Z",
			time.Date(2026, 12, 3, 11, 19, 0, 0, time.UTC)},
		{"minute without offset is London local in winter", "2026-12-25T09:00",
			time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)},
		{"minute without offset is BST in summer", "2026-07-01T08:00",
			time.Date(2026, 7, 1, 7, 0, 0, 0, time.UTC)},
		{"minute with offset", "2026-12-25T09:00+00:00",
			time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ref.ParseQueryTime(tc.input, now)
			if err != nil {
				t.Fatalf("ParseQueryTime: %v", err)
			}
			if !got.Equal(tc.want) {
				t.Errorf("ParseQueryTime(%q) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}

	t.Run("empty means now", func(t *testing.T) {
		got, err := ref.ParseQueryTime("", now)
		if err != nil || !got.Equal(now) {
			t.Errorf("ParseQueryTime(empty) = %v, %v; want now %v", got, err, now)
		}
	})

	t.Run("garbage is an error", func(t *testing.T) {
		if _, err := ref.ParseQueryTime("next Thursday-ish", now); err == nil {
			t.Errorf("ParseQueryTime(garbage) = nil error")
		}
	})
}

func TestNormaliseWindow(t *testing.T) {
	now := time.Date(2026, 12, 3, 11, 20, 0, 0, time.UTC)
	depart := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	arrive := time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC)

	t.Run("depart only", func(t *testing.T) {
		got, err := ref.NormaliseWindow("2026-12-03T12:00:00", "", now)
		if err != nil {
			t.Fatalf("NormaliseWindow: %v", err)
		}
		if !got.HasDepart || got.HasArrive || !got.Depart.Equal(depart) {
			t.Errorf("NormaliseWindow = %+v, want depart %v only", got, depart)
		}
	})

	t.Run("arrive only", func(t *testing.T) {
		got, err := ref.NormaliseWindow("", "2026-12-03T13:00:00", now)
		if err != nil {
			t.Fatalf("NormaliseWindow: %v", err)
		}
		if got.HasDepart || !got.HasArrive || !got.Arrive.Equal(arrive) {
			t.Errorf("NormaliseWindow = %+v, want arrive %v only", got, arrive)
		}
	})

	t.Run("both keeps the pair", func(t *testing.T) {
		got, err := ref.NormaliseWindow("2026-12-03T12:00:00", "2026-12-03T13:00:00", now)
		if err != nil {
			t.Fatalf("NormaliseWindow: %v", err)
		}
		if !got.Depart.Equal(depart) || !got.Arrive.Equal(arrive) {
			t.Errorf("NormaliseWindow = %+v, want the pair", got)
		}
	})

	t.Run("neither means now", func(t *testing.T) {
		got, err := ref.NormaliseWindow("", "", now)
		if err != nil {
			t.Fatalf("NormaliseWindow: %v", err)
		}
		if !got.HasDepart || !got.Depart.Equal(now) {
			t.Errorf("NormaliseWindow = %+v, want depart now", got)
		}
	})

	t.Run("arrive before depart is an error", func(t *testing.T) {
		if _, err := ref.NormaliseWindow("2026-12-03T13:00:00", "2026-12-03T12:00:00", now); err == nil {
			t.Errorf("NormaliseWindow(backwards) = nil error")
		}
	})
}

func TestValidityWindow(t *testing.T) {
	for _, tc := range []struct {
		name        string
		from, to    string
		legStart    string
		legEnd      string
		wantApplies bool
	}{
		{
			name: "live delay applies later today",
			from: "2026-12-03T10:20:00Z", to: "2026-12-04T01:29:00Z",
			legStart: "2026-12-03T11:19:00", legEnd: "2026-12-03T11:29:00",
			wantApplies: true,
		},
		{
			name: "live delay gone tomorrow",
			from: "2026-12-03T10:20:00Z", to: "2026-12-04T01:29:00Z",
			legStart: "2026-12-04T09:00:00", legEnd: "2026-12-04T09:10:00",
			wantApplies: false,
		},
		{
			name: "planned closure covers the early train",
			from: "2026-12-06T04:30:00Z", to: "2026-12-06T09:00:00Z",
			legStart: "2026-12-06T08:09:00", legEnd: "2026-12-06T08:21:00",
			wantApplies: true,
		},
		{
			name: "planned closure over by midday",
			from: "2026-12-06T04:30:00Z", to: "2026-12-06T09:00:00Z",
			legStart: "2026-12-06T12:00:00", legEnd: "2026-12-06T12:11:00",
			wantApplies: false,
		},
		{
			name: "christmas closure applies",
			from: "2026-12-25T04:30:00Z", to: "2026-12-26T01:29:00Z",
			legStart: "2026-12-25T11:00:00", legEnd: "2026-12-25T11:20:00",
			wantApplies: true,
		},
		{
			name: "summer leg compared in UTC",
			from: "2026-07-01T06:00:00Z", to: "2026-07-01T07:30:00Z",
			legStart: "2026-07-01T08:00:00", legEnd: "2026-07-01T08:10:00",
			wantApplies: true,
		},
		{
			name: "summer leg outside the window",
			from: "2026-07-01T06:00:00Z", to: "2026-07-01T06:59:00Z",
			legStart: "2026-07-01T08:00:00", legEnd: "2026-07-01T08:10:00",
			wantApplies: false,
		},
		{
			name: "leg ending as the window opens touches",
			from: "2026-12-03T11:30:00Z", to: "2026-12-03T12:30:00Z",
			legStart: "2026-12-03T11:20:00", legEnd: "2026-12-03T11:30:00",
			wantApplies: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			span := mustSpan(t, tc.from, tc.to)
			got := span.Overlaps(mustLeg(t, tc.legStart), mustLeg(t, tc.legEnd))
			if got != tc.wantApplies {
				t.Errorf("Overlaps = %v, want %v", got, tc.wantApplies)
			}
		})
	}

	t.Run("contains covers a point time", func(t *testing.T) {
		span := mustSpan(t, "2026-12-03T10:20:00Z", "2026-12-04T01:29:00Z")
		if !span.Contains(mustLeg(t, "2026-12-03T11:19:00")) {
			t.Errorf("Contains(morning leg) = false, want true")
		}
		if span.Contains(mustLeg(t, "2026-12-04T09:00:00")) {
			t.Errorf("Contains(next day) = true, want false")
		}
	})

	t.Run("bad validity bounds are an error", func(t *testing.T) {
		if _, err := ref.ParseSpan("2026-12-03T10:20:00Z", "not a time"); err == nil {
			t.Errorf("ParseSpan(bad bound) = nil error")
		}
	})
}
