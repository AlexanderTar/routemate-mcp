package plan

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// windowFor builds the request window the validator sees.
func windowFor(t *testing.T, depart, arrive string) ref.RequestWindow {
	t.Helper()
	now := time.Date(2026, time.December, 3, 15, 0, 0, 0, time.UTC)
	window, err := ref.NormaliseWindow(depart, arrive, now)
	if err != nil {
		t.Fatalf("NormaliseWindow: %v", err)
	}
	return window
}

func loadOptions(t *testing.T, name string) []Option {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	options, err := parseJourneyResults(raw)
	if err != nil {
		t.Fatalf("parsing %s: %v", name, err)
	}
	return options
}

// hayesSection mirrors a live probe: the Elizabeth line leg leaves at
// 08:09 through the West Drayton to Slough section closed until 09:00, and
// carries the closure as a planned-work issue over 04:30 to 09:00.
func hayesSection(t *testing.T) Option {
	t.Helper()
	options := loadOptions(t, "j_sun_0830_hayes_slough.trimmed.json")
	option := options[2]
	leg := &option.Legs[0]
	leg.Issues = append(leg.Issues, issues.Issue{
		Severity: issues.SeverityMajor,
		Kind:     issues.KindPlannedWork,
		Text:     "ELIZABETH LINE: Sunday 6 December, until 0900, no service between West Drayton and Slough.",
		Line:     "elizabeth",
		Place:    "West Drayton-Slough",
		Validity: ref.Span{
			Start: time.Date(2026, 12, 6, 4, 30, 0, 0, time.UTC),
			End:   time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC),
		},
	})
	return option
}

func TestValidateOptions(t *testing.T) {
	t.Run("real joins block the train through the closure, not the replacement bus", func(t *testing.T) {
		planner, _ := testPlannerWithStatus(t,
			"j_sun_0830_hayes_slough.trimmed.json",
			"line_status_range_weekend_detail.trimmed.json")
		got, err := planner.Plan(t.Context(), "910GHAYESAH", "910GSLOUGH",
			Preferences{}, Times{ArriveBy: "2026-12-06T08:30:00+00:00"}, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if len(got.Options) != 3 {
			t.Fatalf("Plan returned %d options, want 3", len(got.Options))
		}
		var bus *Option
		for i := range got.Options {
			if len(got.Options[i].Legs) > 0 && got.Options[i].Legs[0].Mode == "replacement-bus" {
				bus = &got.Options[i]
			}
		}
		if bus == nil {
			t.Fatalf("no replacement-bus option: %+v", got.Options)
		}
		var workaround bool
		for _, issue := range bus.Legs[0].Issues {
			if issue.Kind == issues.KindPlannedWork {
				workaround = true
			}
		}
		if !workaround {
			t.Errorf("replacement bus carries no planned-work issue: the join missed the closure")
		}
		if bus.Blocked {
			t.Errorf("replacement bus workaround is marked blocked")
		}
		var train *Option
		for i := range got.Options {
			if len(got.Options[i].Legs) > 0 && got.Options[i].Legs[0].Mode == "elizabeth-line" {
				train = &got.Options[i]
			}
		}
		if train == nil {
			t.Fatalf("no elizabeth-line option: %+v", got.Options)
		}
		if !train.Blocked {
			t.Errorf("direct train through the closed section is not marked blocked")
		}
	})

	t.Run("blocking severity marks its option blocked", func(t *testing.T) {
		option := hayesSection(t)
		option.Legs[0].Issues = []issues.Issue{{
			Severity: issues.SeverityBlocking,
			Kind:     issues.KindStationClosure,
			Text:     "Bayswater: Closure.",
			Line:     "elizabeth",
			Place:    "Hayes & Harlington",
		}}
		kept, _ := validateOptions([]Option{option}, windowFor(t, "", "2026-12-06T08:30:00+00:00"), 0)
		if len(kept) != 1 || !kept[0].Blocked {
			t.Errorf("blocking issue did not mark the option blocked: %+v", kept)
		}
	})

	t.Run("options missing the window fall back to the closest marked outside it", func(t *testing.T) {
		options := loadOptions(t, "j_sat_dalston_canadawater_overground_only.trimmed.json")
		kept, notice := validateOptions(options, windowFor(t, "2026-12-05T12:00:00+00:00", "2026-12-05T14:00:00+00:00"), 0)
		if len(kept) == 0 {
			t.Fatalf("validateOptions returned nothing, want the closest options")
		}
		for _, option := range kept {
			if !option.OutsideWindow {
				t.Errorf("fallback option arriving %v is not marked outside the window", option.Arrive)
			}
		}
		if notice == "" {
			t.Errorf("fallback carries no notice saying nothing fits")
		}
		if got := kept[0].Arrive.Format("15:04"); got != "00:31" {
			t.Errorf("closest fallback arrives at %v, want 00:31", got)
		}
	})

	t.Run("christmas morning options miss a daytime window", func(t *testing.T) {
		options := loadOptions(t, "j_xmas_day_kx_canadawater.trimmed.json")
		kept, notice := validateOptions(options, windowFor(t, "2026-12-25T06:00:00+00:00", "2026-12-25T12:00:00+00:00"), 0)
		if len(kept) != 3 {
			t.Fatalf("validateOptions returned %d options, want all 3 as closest fallbacks", len(kept))
		}
		for _, option := range kept {
			if !option.OutsideWindow {
				t.Errorf("christmas option arriving %v is not marked outside the window", option.Arrive)
			}
		}
		if notice == "" {
			t.Errorf("fallback carries no notice saying nothing fits")
		}
		if got := kept[0].Arrive.Format("15:04"); got != "05:23" {
			t.Errorf("closest fallback arrives at %v, want 05:23", got)
		}
	})

	t.Run("arrive-by-only answers hours early fall outside the window", func(t *testing.T) {
		options := loadOptions(t, "j_sat_dalston_canadawater_overground_only.trimmed.json")
		kept, notice := validateOptions(options, windowFor(t, "", "2026-12-05T14:00:00+00:00"), 0)
		if len(kept) != 3 {
			t.Fatalf("validateOptions returned %d options, want the 3 closest fallbacks", len(kept))
		}
		for _, option := range kept {
			if !option.OutsideWindow {
				t.Errorf("last train arriving %v is not marked outside the window", option.Arrive)
			}
		}
		if notice == "" {
			t.Errorf("fallback carries no notice saying nothing fits")
		}
		if got := kept[0].Arrive.Format("15:04"); got != "00:31" {
			t.Errorf("closest fallback arrives at %v, want 00:31", got)
		}
	})

	t.Run("christmas morning arrive-by-only answers fall outside the window", func(t *testing.T) {
		options := loadOptions(t, "j_xmas_day_kx_canadawater.trimmed.json")
		kept, notice := validateOptions(options, windowFor(t, "", "2026-12-25T12:00:00+00:00"), 0)
		if len(kept) != 3 {
			t.Fatalf("validateOptions returned %d options, want the 3 closest fallbacks", len(kept))
		}
		for _, option := range kept {
			if !option.OutsideWindow {
				t.Errorf("night bus arriving %v is not marked outside the window", option.Arrive)
			}
		}
		if notice == "" {
			t.Errorf("fallback carries no notice saying nothing fits")
		}
		if got := kept[0].Arrive.Format("15:04"); got != "05:23" {
			t.Errorf("closest fallback arrives at %v, want 05:23", got)
		}
	})

	t.Run("max options defaults to four and cuts blocked options first", func(t *testing.T) {
		options := loadOptions(t, "j_kx_cw.json")
		six := make([]Option, 0, 6)
		for range 2 {
			six = append(six, options...)
		}
		kept, _ := validateOptions(six, windowFor(t, "2026-12-03T11:00:00+00:00", "2026-12-03T12:00:00+00:00"), 0)
		if len(kept) != 4 {
			t.Errorf("validateOptions kept %d of 6 fitting options, want the default 4", len(kept))
		}
		three := loadOptions(t, "j_kx_cw.json")
		three[0].Blocked, three[1].Blocked = true, true
		kept, _ = validateOptions(three, windowFor(t, "2026-12-03T11:00:00+00:00", "2026-12-03T12:00:00+00:00"), 2)
		if len(kept) != 2 {
			t.Fatalf("validateOptions kept %d options, want 2", len(kept))
		}
		if !slices.ContainsFunc(kept, func(option Option) bool { return !option.Blocked }) {
			t.Errorf("cap kept only blocked options while a usable one was cut")
		}
	})

	t.Run("fitting options pass through untouched", func(t *testing.T) {
		options := loadOptions(t, "j_kx_cw.json")
		kept, notice := validateOptions(options, windowFor(t, "2026-12-03T11:00:00+00:00", "2026-12-03T12:00:00+00:00"), 0)
		if len(kept) != len(options) {
			t.Errorf("validateOptions kept %d of %d fitting options", len(kept), len(options))
		}
		for _, option := range kept {
			if option.Blocked || option.OutsideWindow {
				t.Errorf("fitting option was flagged: %+v", option)
			}
		}
		if notice != "" {
			t.Errorf("fitting options carry an unexpected notice %q", notice)
		}
	})
}

// kewDiversion carries the wording seen on a live probe: route 70 towards
// South Kensington does not serve Chiswick Business Park.
const kewDiversion = "ROUTE 70 towards South Kensington is on diversion. " +
	"STOPS NOT SERVED: Chiswick High Road, 'Chiswick Business Park' and Hogarth Roundabout. " +
	"Buses towards South Kensington start at Roslin Road."

func TestValidateBusSkip(t *testing.T) {
	attachDiversion := func(t *testing.T, text string) []Option {
		t.Helper()
		options := loadOptions(t, "j_sun_kew_earlscourt.trimmed.json")
		for i := range options {
			for j := range options[i].Legs {
				leg := &options[i].Legs[j]
				if leg.Mode == "bus" && leg.Line == "70" && leg.BoardingStop == "Chiswick Business Park" {
					leg.Issues = append(leg.Issues, issues.Issue{
						Severity: issues.SeverityMajor,
						Kind:     issues.KindBusDiversion,
						Text:     text,
						Line:     "70",
						Place:    "Bollo Lane",
						Validity: ref.Span{Start: leg.Start, End: leg.End},
					})
				}
			}
		}
		return options
	}
	window := windowFor(t, "2026-12-06T11:00:00+00:00", "2026-12-06T12:00:00+00:00")

	t.Run("skipped boarding stop marks the bus leg major", func(t *testing.T) {
		kept, _ := validateOptions(attachDiversion(t, kewDiversion), window, 0)
		var found bool
		for _, option := range kept {
			for _, leg := range option.Legs {
				if leg.Mode != "bus" || leg.BoardingStop != "Chiswick Business Park" {
					continue
				}
				found = true
				var major bool
				for _, issue := range leg.Issues {
					if issue.Kind == issues.KindBusDiversion && issue.Severity == issues.SeverityMajor {
						major = true
					}
				}
				if !major {
					t.Errorf("bus leg issues = %v, want a major diversion issue", leg.Issues)
				}
			}
		}
		if !found {
			t.Fatalf("no route 70 leg boarding at Chiswick Business Park")
		}
	})

	t.Run("served boarding stop leaves the bus leg alone", func(t *testing.T) {
		kept, _ := validateOptions(attachDiversion(t, "ROUTE 70 on diversion. STOPS NOT SERVED: Kew Bridge."), window, 0)
		for _, option := range kept {
			for _, leg := range option.Legs {
				if leg.Mode != "bus" || leg.BoardingStop != "Chiswick Business Park" {
					continue
				}
				for _, issue := range leg.Issues {
					if issue.Kind == issues.KindBusDiversion && issue.Place == "Chiswick Business Park" {
						t.Errorf("bus leg gained a skip issue it should not have: %+v", issue)
					}
				}
			}
		}
	})

	t.Run("skipped alighting stop marks the bus leg major", func(t *testing.T) {
		at := time.Date(2026, time.December, 6, 11, 27, 0, 0, time.UTC)
		option := Option{Legs: []Leg{{
			Mode:         "bus",
			Line:         "70",
			BoardingStop: "A", AlightingStop: "B",
			Start: at, End: at.Add(4 * time.Minute),
			Issues: []issues.Issue{{
				Severity: issues.SeverityMinor,
				Kind:     issues.KindBusDiversion,
				Text:     "ROUTE 70 on diversion. STOPS NOT SERVED: B.",
				Line:     "70",
				Place:    "Bollo Lane",
				Validity: ref.Span{Start: at.Add(-time.Hour), End: at.Add(time.Hour)},
			}},
		}}}
		kept, _ := validateOptions([]Option{option}, window, 0)
		for _, leg := range kept[0].Legs {
			for _, issue := range leg.Issues {
				if issue.Kind == issues.KindBusDiversion && issue.Severity != issues.SeverityMajor {
					t.Errorf("alighting skip severity = %q, want major", issue.Severity)
				}
			}
		}
	})

	// A diversion that runs only at night does not stop a daytime bus, even
	// when the traveller boards at a skipped stop: the skipped-stop
	// promotion to major applies only when the diversion's window covers
	// the leg, and an out-of-window major drops to minor.
	t.Run("night-only diversion respects validity", func(t *testing.T) {
		night := ref.Span{
			Start: time.Date(2026, time.December, 6, 21, 0, 0, 0, time.UTC),
			End:   time.Date(2026, time.December, 7, 5, 0, 0, 0, time.UTC),
		}
		attachNight := func(t *testing.T, start, end time.Time) []Option {
			t.Helper()
			options := loadOptions(t, "j_sun_kew_earlscourt.trimmed.json")
			for i := range options {
				for j := range options[i].Legs {
					leg := &options[i].Legs[j]
					if leg.Mode == "bus" && leg.Line == "70" && leg.BoardingStop == "Chiswick Business Park" {
						leg.Start, leg.End = start, end
						leg.Issues = append(leg.Issues, issues.Issue{
							Severity: issues.SeverityMinor,
							Kind:     issues.KindBusDiversion,
							Text:     kewDiversion,
							Line:     "70",
							Place:    "Bollo Lane",
							Validity: night,
						})
					}
				}
			}
			return options
		}
		major := func(options []Option) bool {
			for _, option := range options {
				for _, leg := range option.Legs {
					if leg.Mode != "bus" || leg.Line != "70" {
						continue
					}
					for _, issue := range leg.Issues {
						if issue.Kind == issues.KindBusDiversion && issue.Severity == issues.SeverityMajor {
							return true
						}
					}
				}
			}
			return false
		}
		day := time.Date(2026, time.December, 6, 11, 27, 0, 0, time.UTC)
		for _, tc := range []struct {
			name       string
			start, end time.Time
			window     ref.RequestWindow
			major      bool
		}{
			{
				name:  "night-only diversion is not major for a daytime leg",
				start: day, end: day.Add(4 * time.Minute),
				window: windowFor(t, "2026-12-06T11:00:00+00:00", "2026-12-06T12:00:00+00:00"),
			},
			{
				name:  "night-only diversion is major for a night leg",
				start: night.Start.Add(2*time.Hour + 30*time.Minute), end: night.Start.Add(2*time.Hour + 45*time.Minute),
				window: windowFor(t, "2026-12-06T23:00:00+00:00", "2026-12-07T00:00:00+00:00"),
				major:  true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				kept, _ := validateOptions(attachNight(t, tc.start, tc.end), tc.window, 0)
				if len(kept) == 0 {
					t.Fatal("validateOptions kept no options")
				}
				if got := major(kept); got != tc.major {
					t.Errorf("diverted leg major = %v, want %v", got, tc.major)
				}
			})
		}
	})
}
