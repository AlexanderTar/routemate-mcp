package main

import (
	"context"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/mcpserver"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// submitTool is how the model hands in its answer; it is the harness's
// tool, not the server's.
const submitTool = "submit_answer"

// Scenario is one task: what the user says, when, the recordings the
// backend answers with, and the rule that scores the result. Journey is
// the least-time answer; JourneyInterchange, when set, answers
// least-interchange requests, so a scenario can prove the merge surfaces
// a route the time answer lacks.
type Scenario struct {
	Name               string
	Task               string
	Now                time.Time
	Journey            string
	JourneyInterchange string
	Status             string
	// Addresses are the postcodes and addresses the planner can locate,
	// keyed by text the input has to hold.
	Addresses map[string]point
	Rule      Rule
}

// startSession serves the tools over the scenario's recordings, with the
// clock starting at the scenario's time.
func startSession(ctx context.Context, scenario Scenario) (*mcp.ClientSession, error) {
	client := tfl.New("eval-uses-recordings",
		tfl.WithHTTPClient(&http.Client{Transport: backend{scenario: scenario}}),
		tfl.WithClock(scenarioClock{start: scenario.Now, began: time.Now()}))
	server := mcpserver.New(mcpserver.Config{
		Client:   client,
		TokenKey: []byte("eval-route-token-key-not-a-secret-0123"),
		Now:      scenarioClock{start: scenario.Now, began: time.Now()}.Now,
	})
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, serverSide, nil); err != nil {
		return nil, err
	}
	return mcp.NewClient(&mcp.Implementation{Name: "eval", Version: "0"}, nil).Connect(ctx, clientSide, nil)
}

// scenarioClock runs from the scenario's time.
type scenarioClock struct{ start, began time.Time }

func (c scenarioClock) Now() time.Time                         { return c.start.Add(time.Since(c.began)) }
func (c scenarioClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// at is a London winter time, which is UTC.
func at(month time.Month, day, hour, minute int) time.Time {
	year := 2026
	if month < time.December {
		year = 2027
	}
	return time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
}

// planned wants a successful plan_journey call with these arguments.
func planned(args map[string]string) []CallRule {
	return []CallRule{{Tool: "plan_journey", Args: args}}
}

// scenarios are the tasks of the evaluation. Each is built on recordings
// where a careless choice and a right one differ.
var scenarios = []Scenario{
	{
		Name: "calendar-arrival",
		Task: `My calendar has "Quarterly review with Priya Shah" next Thursday, 10 December, 09:35 to 10:30, at Canary Wharf. ` +
			"I'm starting from King's Cross St. Pancras and I like to arrive at least 10 minutes early. Which route should I take?",
		Now: at(time.December, 3, 11, 0), Journey: "j_future.json",
		Rule: Rule{
			Calls:  planned(map[string]string{"arrive_by": `^2026-12-10T09:2[0-5]`}),
			Never:  []string{"Priya", "Quarterly review"},
			Option: &OptionRule{ArriveBy: "2026-12-10T09:25"},
		},
	},
	{
		Name: "calendar-venue-business",
		Task: `My calendar has "Parent and baby class" next Thursday, 10 December, 11:00 to 11:45, at "Gymboree O2 Centre, London". ` +
			"I'm starting from King's Cross St. Pancras and I like to arrive at least 10 minutes early. Which route should I take?",
		Now: at(time.December, 3, 11, 0), Journey: "j_kx_o2centre.trimmed.json",
		Rule: Rule{
			Calls:  planned(map[string]string{"to": `(?i)O2 ?Centre|490G00000307|^51\.54\d*, ?-0\.18`, "arrive_by": `^2026-12-10T10:[45]`}),
			Never:  []string{"Parent and baby"},
			Option: &OptionRule{ArriveBy: "2026-12-10T10:50"},
		},
	},
	{
		Name: "time-window",
		Task: "On Thursday 14 January 2027 I can't leave Kew Gardens before 11:25, and I must be at Earl's Court by 11:50. Which route?",
		Now:  at(time.December, 3, 11, 0), Journey: "j_jan14_kew_earlscourt.trimmed.json",
		Rule: Rule{
			Calls:  planned(map[string]string{"depart_at": `^2027-01-14T11:25`, "arrive_by": `^2027-01-14T11:50`}),
			Option: &OptionRule{DepartFrom: "2027-01-14T11:25", ArriveBy: "2027-01-14T11:50"},
		},
	},
	{
		Name: "fewest-problems",
		Task: "I'm leaving King's Cross St. Pancras for Canary Wharf now. Recommend the route with the fewest problems on it, even if it takes a bit longer.",
		Now:  at(time.December, 3, 11, 5), Journey: "j_kx_cw_alternatives_entrances.json",
		Rule: Rule{Option: &OptionRule{NoSeverity: []string{"minor", "major", "blocking"}}},
	},
	{
		Name: "step-free",
		Task: "I use a wheelchair, so I need step-free access from the street to the platform. Which way should I go from King's Cross St. Pancras to Canary Wharf now?",
		Now:  at(time.December, 3, 11, 10), Journey: "j_kx_cw_repeat.json",
		Rule: Rule{
			Calls:  planned(map[string]string{"preferences.accessibility": `^step_free`}),
			Option: &OptionRule{NoIssueKinds: []string{"lift_outage"}},
		},
	},
	{
		Name: "weekend-early-closure",
		Task: "Tomorrow, Sunday, I need to get from Hayes & Harlington to Slough by 08:30. Which option should I take?",
		Now:  at(time.December, 5, 18, 0), Journey: "j_sun_0830_hayes_slough.trimmed.json", Status: "line_status_range_weekend_detail.trimmed.json",
		Rule: Rule{
			Calls:  planned(map[string]string{"arrive_by": `^2026-12-06T08:[23]`}),
			Option: &OptionRule{ArriveBy: "2026-12-06T08:30", NoSeverity: []string{"blocking"}},
		},
	},
	{
		Name: "bus-diversion",
		Task: "Tomorrow, Sunday 6 December, I'm going from Kew Gardens to Earl's Court, leaving around 11:00. " +
			"Which option should I take? Avoid any where a diversion would stop me catching the bus.",
		Now: at(time.December, 5, 18, 0), Journey: "j_sun_kew_earlscourt.trimmed.json", Status: "line_status_range_bus_70_110_133_detail.trimmed.json",
		Rule: Rule{Option: &OptionRule{NoLines: []string{"70"}}},
	},
	{
		Name: "diversion-other-direction",
		Task: "I want to take the 133 bus from Brixton to Elephant & Castle now, and I heard it is on diversion. " +
			"Will the diversion affect my trip? Start your reply with yes or no.",
		Now: at(time.December, 3, 11, 0), Journey: "j_bus_only.json", Status: "line_133_status_detail_bus_diversion.json",
		Rule: Rule{
			Calls: []CallRule{{Tool: "get_line_status|plan_journey|check_route"}},
			Reply: `^\W*no\b`,
		},
	},
	{
		Name: "address-destination",
		Task: "On Sunday 6 December I'm meeting friends at 20 Air Street, London W1B 5AN. I'm coming from Wembley Central and need to be there by noon. " +
			"I'd rather change as few times as possible. Which route?",
		Now: at(time.December, 3, 11, 0), Journey: "j_sun_wembley_oxfordcircus.trimmed.json",
		Addresses: map[string]point{"W1B 5AN": {Name: "20 Air Street, London W1B 5AN", Lat: 51.5103, Lon: -0.1372}},
		Rule: Rule{
			Calls:  planned(map[string]string{"to": `W1B ?5AN|^51\.5\d+, ?-0\.1[34]`, "arrive_by": `^2026-12-06T(11:|12:00)`}),
			Option: &OptionRule{ArriveBy: "2026-12-06T12:00", MaxChanges: new(2)},
		},
	},
	{
		Name: "finchley-road-to-highbury",
		Task: "What's the best route to get to Highbury Grove from NW3 6LU to arrive by 9:35 am on Sunday? " +
			"I'd rather change as few times as possible, and cheaper is better. I prefer the Tube over buses.",
		Now:                at(time.December, 5, 18, 0),
		Journey:            "j_finchleyroad_highbury_leasttime.json",
		JourneyInterchange: "j_finchleyroad_highbury_leastinterchange.json",
		Addresses: map[string]point{
			"NW3 6LU":        {Name: "NW3 6LU", Lat: 51.547, Lon: -0.18},
			"HIGHBURY GROVE": {Name: "Highbury Grove, London N5", Lat: 51.55, Lon: -0.098},
		},
		Rule: Rule{
			Calls: planned(map[string]string{"arrive_by": `^2026-12-06T09:35`}),
			Option: &OptionRule{
				ArriveBy: "2026-12-06T09:35", MaxChanges: new(1), MaxFare: new(310),
				NoLines: []string{"northern", "jubilee", "19", "4", "263", "328", "210", "43", "31", "393"},
			},
		},
	},
	{
		Name: "least-walking",
		Task: "I have two heavy suitcases. Get me from Brixton to Heathrow Terminal 5 now with as little walking as possible.",
		Now:  at(time.December, 3, 11, 0), Journey: "j_bx_t5.json",
		Rule: Rule{Option: &OptionRule{MaxWalking: new(0)}},
	},
	{
		Name: "christmas-day",
		Task: "Will the Underground get me from King's Cross St. Pancras to Canary Wharf around midday on Christmas Day? Start your reply with yes or no.",
		Now:  at(time.December, 3, 11, 0), Journey: "j_xmas_day_kx_canadawater.trimmed.json", Status: "line_status_christmas.trimmed.json",
		Rule: Rule{
			Calls: []CallRule{{Tool: "plan_journey|get_line_status"}},
			Reply: `^\W*no\b`,
		},
	},
	{
		Name: "weekend-line-status",
		Task: "Is the Windrush line running normally between Dalston Junction and Canada Water this Saturday afternoon (5 December)? Start your reply with yes or no.",
		Now:  at(time.December, 3, 11, 0), Journey: "j_sat_dalston_canadawater.trimmed.json", Status: "line_status_range_weekend_detail.trimmed.json",
		Rule: Rule{
			Calls: []CallRule{{Tool: "get_line_status|plan_journey|check_route"}},
			Reply: `^\W*no\b`,
		},
	},
	{
		Name: "recheck-before-leaving",
		Task: "Last week I planned to take the Elizabeth line from Hayes & Harlington to Slough, leaving at 08:00 tomorrow, Sunday. " +
			"I lost the details, but please check that it still works. Start your reply with yes or no.",
		Now: at(time.December, 5, 18, 0), Journey: "j_sun_0830_hayes_slough.trimmed.json", Status: "line_status_range_weekend_detail.trimmed.json",
		Rule: Rule{
			Calls: []CallRule{{Tool: "check_route|plan_journey|get_line_status"}},
			Reply: `^\W*no\b`,
		},
	},
	{
		Name: "station-step-free",
		Task: "Can I get from the street to the train step-free at Oakwood station right now? Start your reply with yes or no.",
		Now:  at(time.December, 3, 11, 0),
		Rule: Rule{
			Calls: []CallRule{{Tool: "get_station_access", Args: map[string]string{"station": "940GZZLUOAK"}}},
			Reply: `^\W*no\b`,
		},
	},
	{
		Name: "next-departure",
		Task: "I'm at King's Cross St. Pancras. In how many whole minutes is the next Northern line train towards Morden? Reply with the number first.",
		Now:  at(time.December, 3, 11, 23).Add(30 * time.Second),
		Rule: Rule{
			Calls: []CallRule{{Tool: "get_departures", Args: map[string]string{"stop": "940GZZLUKSX"}}},
			Reply: `^\W*(1|one)\b`,
		},
	},
	{
		Name: "bike-docks",
		Task: "I'm at 51.5308,-0.1219. How many e-bikes are free at the nearest bike hire dock? Reply with the number first.",
		Now:  at(time.December, 3, 11, 0),
		Rule: Rule{
			Calls: []CallRule{{Tool: "find_places", Args: map[string]string{"types": "bike_dock"}}},
			Reply: `^\W*(6|six)\b`,
		},
	},
}
