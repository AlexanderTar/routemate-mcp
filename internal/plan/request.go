package plan

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// The two answer shapes CallOptions.Detail selects.
const (
	DetailSummary = "summary"
	DetailFull    = "full"
)

// publicModes are the backend modes the product plans with: public
// transport, walking and cycle. Driving, flying and hire-for-reward modes
// are never requested: avoiding one mode must not pull in cars, taxis or
// planes. The full backend catalogue also holds black-cab-as-customer,
// black-cab-as-driver, electric-car, goods-vehicle-as-driver,
// motorbike-scooter, plane, private-car, private-coach-as-customer,
// private-coach-as-driver, private-hire-as-customer, private-hire-as-driver
// and taxi, all excluded here.
var publicModes = []string{
	"bus", "cable-car", "coach", "cycle", "cycle-hire", "dlr",
	"elizabeth-line", "interchange-keep-sitting", "interchange-secure",
	"international-rail", "national-rail", "overground", "replacement-bus",
	"river-bus", "river-tour", "tram", "tube", "walking",
}

// accessPreference maps caller accessibility levels onto backend values.
var accessPreference = map[string]string{
	"step_free_to_platform": "StepFreeToPlatform",
	"step_free_to_train":    "StepFreeToVehicle",
	"no_stairs":             "NoSolidStairs",
	"no_escalators":         "NoEscalators",
	"no_lifts":              "NoElevators",
}

// optimisePreference maps caller ranking onto backend values. Cheapest
// and balanced have no backend equivalent: they fetch the time and
// interchange answers and rank locally, so they map to no preference.
var optimisePreference = map[string]string{
	"fastest":        "LeastTime",
	"fewest_changes": "LeastInterchange",
	"least_walking":  "LeastWalking",
	"cheapest":       "",
	"balanced":       "",
}

// walkSpeedValue maps caller pace onto backend values.
var walkSpeedValue = map[string]string{
	"slow":    "Slow",
	"average": "Average",
	"fast":    "Fast",
}

// Preferences are the per-call caller choices the planner maps onto
// backend journey parameters.
type Preferences struct {
	// ModesOnly restricts the request to these backend mode ids.
	ModesOnly []string
	// ModesAvoid excludes these backend mode ids.
	ModesAvoid []string
	// Access holds accessibility levels: none, step_free_to_platform,
	// step_free_to_train, no_stairs, no_escalators, no_lifts.
	Access []string
	// Optimise ranks options: fastest, fewest_changes, least_walking,
	// cheapest or balanced (the default when unset).
	Optimise string
	// MaxWalking caps walking minutes; zero leaves the backend default.
	MaxWalking int
	// WalkSpeed paces walking legs: slow, average, fast.
	WalkSpeed string
	// Cycle adds cycling: none, own_bike, cycle_hire.
	Cycle string
}

// Times carries the requested trip time: depart only, arrive only, or
// both as a window. Empty means now.
type Times struct {
	DepartAt string
	ArriveBy string
}

// CallOptions carries the remaining per-call inputs.
type CallOptions struct {
	Via        string
	MaxOptions int
	// Detail selects the option shape: summary or full.
	Detail string
}

// Applied echoes the preferences and times the planner actually used.
type Applied struct {
	From       string
	To         string
	Via        string
	DepartAt   string
	ArriveBy   string
	Modes      []string
	ModesAvoid []string
	Access     []string
	Optimise   string
	MaxWalking int
	WalkSpeed  string
	Cycle      string
	MaxOptions int
	Detail     string
	MultiModal bool
}

// Query is one backend journey request: the path to fetch plus the echo
// of what the caller asked for.
type Query struct {
	From    string
	To      string
	Path    string
	Applied Applied
}

// BuildQuery maps preferences, times and call options onto one backend
// journey request path.
func BuildQuery(from, to string, prefs Preferences, times Times, opts CallOptions, now time.Time) (Query, error) {
	window, err := ref.NormaliseWindow(times.DepartAt, times.ArriveBy, now)
	if err != nil {
		return Query{}, fmt.Errorf("plan: %w", err)
	}
	detail := cmp.Or(opts.Detail, DetailSummary)
	if detail != DetailSummary && detail != DetailFull {
		return Query{}, fmt.Errorf("plan: unknown detail %q (want summary or full)", opts.Detail)
	}
	if opts.MaxOptions < 0 {
		return Query{}, fmt.Errorf("plan: negative max_options %d (want zero for the default 4, or more)", opts.MaxOptions)
	}
	access, err := mapAccess(prefs.Access)
	if err != nil {
		return Query{}, err
	}
	optimise, err := mapOptimise(prefs.Optimise)
	if err != nil {
		return Query{}, err
	}
	speed, err := mapWalkSpeed(prefs.WalkSpeed)
	if err != nil {
		return Query{}, err
	}
	cycle, err := mapCycle(prefs.Cycle)
	if err != nil {
		return Query{}, err
	}
	if prefs.MaxWalking < 0 {
		return Query{}, fmt.Errorf("plan: negative max walking minutes %d", prefs.MaxWalking)
	}
	for _, mode := range slices.Concat(prefs.ModesOnly, prefs.ModesAvoid) {
		if !slices.Contains(publicModes, mode) {
			return Query{}, fmt.Errorf("plan: unknown mode %q (want %s)", mode, strings.Join(publicModes, ", "))
		}
	}
	modes, multiModal := mapModes(prefs.ModesOnly, prefs.ModesAvoid, prefs.Cycle)

	params := url.Values{}
	if window.HasDepart || window.HasArrive {
		at := window.Depart
		timeIs := "Departing"
		if window.HasArrive {
			at, timeIs = window.Arrive, "Arriving"
		}
		local := at.In(ref.London())
		params.Set("date", local.Format("20060102"))
		params.Set("time", local.Format("1504"))
		params.Set("timeIs", timeIs)
	}
	if opts.Via != "" {
		params.Set("via", opts.Via)
	}
	if len(modes) > 0 {
		params.Set("mode", joinComma(modes))
	}
	if access != "" {
		params.Set("accessibilityPreference", access)
	}
	if optimise != "" {
		params.Set("journeyPreference", optimise)
	}
	if prefs.MaxWalking > 0 {
		params.Set("maxWalkingMinutes", fmt.Sprintf("%d", prefs.MaxWalking))
	}
	if speed != "" {
		params.Set("walkingSpeed", speed)
	}
	if cycle != "" {
		params.Set("cyclePreference", cycle)
	}
	params.Set("useMultiModalCall", fmt.Sprintf("%t", multiModal))

	departEcho, arriveEcho := "", ""
	if window.HasDepart {
		departEcho = window.Depart.Format(time.RFC3339)
	}
	if window.HasArrive {
		arriveEcho = window.Arrive.Format(time.RFC3339)
	}
	return Query{
		From: from,
		To:   to,
		Path: "/Journey/JourneyResults/" + url.PathEscape(from) +
			"/to/" + url.PathEscape(to) + "?" + params.Encode(),
		Applied: Applied{
			From: from, To: to, Via: opts.Via,
			DepartAt: departEcho, ArriveBy: arriveEcho,
			Modes: modes, ModesAvoid: slices.Clone(prefs.ModesAvoid),
			Access: slices.Clone(prefs.Access), Optimise: prefs.Optimise,
			MaxWalking: prefs.MaxWalking, WalkSpeed: prefs.WalkSpeed,
			Cycle:      cmp.Or(prefs.Cycle, "none"),
			MaxOptions: cmp.Or(opts.MaxOptions, defaultMaxOptions), Detail: detail,
			MultiModal: multiModal,
		},
	}, nil
}

// mapModes turns only/avoid lists into the backend include list. Only
// lists restrict directly; avoid lists request the remaining public modes,
// never driving, flying or hire modes. A cycle preference adds its mode
// under a restriction, so asking for a bike still changes the request.
// With no restriction the backend picks up the extra modes itself.
func mapModes(only, avoid []string, cycle string) (modes []string, multiModal bool) {
	if len(only) > 0 {
		seen := map[string]bool{}
		for _, mode := range only {
			seen[mode] = true
		}
		seen[cycleMode(cycle)] = true
		delete(seen, "")
		return slices.Sorted(maps.Keys(seen)), false
	}
	if len(avoid) > 0 {
		skipped := map[string]bool{}
		for _, mode := range avoid {
			skipped[mode] = true
		}
		var kept []string
		for _, mode := range publicModes {
			if !skipped[mode] {
				kept = append(kept, mode)
			}
		}
		return kept, false
	}
	return nil, true
}

// cycleMode names the backend mode a cycle preference needs: the caller's
// own bike travels as cycle, a hired bike as cycle-hire, and no preference
// needs none.
func cycleMode(cycle string) string {
	switch cycle {
	case "own_bike":
		return "cycle"
	case "cycle_hire":
		return "cycle-hire"
	default:
		return ""
	}
}

func joinComma(parts []string) string { return strings.Join(parts, ",") }

func mapAccess(levels []string) (string, error) {
	var mapped []string
	for _, level := range levels {
		if level == "" || level == "none" {
			continue
		}
		value, ok := accessPreference[level]
		if !ok {
			return "", fmt.Errorf("plan: unknown accessibility level %q (want none, step_free_to_platform, step_free_to_train, no_stairs, no_escalators or no_lifts)", level)
		}
		mapped = append(mapped, value)
	}
	return joinComma(slices.Sorted(slices.Values(mapped))), nil
}

func mapOptimise(optimise string) (string, error) {
	if optimise == "" {
		return "", nil
	}
	value, ok := optimisePreference[optimise]
	if !ok {
		return "", fmt.Errorf("plan: unknown optimise %q (want fastest, fewest_changes, least_walking, cheapest or balanced)", optimise)
	}
	return value, nil
}

// walkingConcern reports whether the caller stated a walking need: a
// cap or a pace. Those plans add a LeastWalking fetch to the default
// pair, so a low-walking route can still surface.
func walkingConcern(prefs Preferences) bool {
	return prefs.MaxWalking > 0 || prefs.WalkSpeed != ""
}

// BuildQueries maps one caller request onto one backend journey request
// per ranking asked for. An explicit fastest, fewest_changes or
// least_walking request stays a single call, as today. With no optimise,
// balanced or cheapest the planner asks for LeastTime and
// LeastInterchange together, adding LeastWalking when walking is a
// stated concern, and merges the answers. The Applied echo keeps the
// caller's optimise, not the backend preference each query used.
func BuildQueries(from, to string, prefs Preferences, times Times, opts CallOptions, now time.Time) ([]Query, error) {
	switch prefs.Optimise {
	case "", "balanced", "cheapest":
		wants := []string{"fastest", "fewest_changes"}
		if walkingConcern(prefs) {
			wants = append(wants, "least_walking")
		}
		queries := make([]Query, 0, len(wants))
		for _, want := range wants {
			overridden := prefs
			overridden.Optimise = want
			query, err := BuildQuery(from, to, overridden, times, opts, now)
			if err != nil {
				return nil, err
			}
			query.Applied.Optimise = prefs.Optimise
			if prefs.Optimise == "" {
				query.Applied.Optimise = "balanced"
			}
			queries = append(queries, query)
		}
		return queries, nil
	default:
		query, err := BuildQuery(from, to, prefs, times, opts, now)
		if err != nil {
			return nil, err
		}
		return []Query{query}, nil
	}
}

func mapWalkSpeed(speed string) (string, error) {
	if speed == "" {
		return "", nil
	}
	value, ok := walkSpeedValue[speed]
	if !ok {
		return "", fmt.Errorf("plan: unknown walk speed %q (want slow, average or fast)", speed)
	}
	return value, nil
}

func mapCycle(cycle string) (string, error) {
	switch cycle {
	case "", "none":
		return "", nil
	case "own_bike":
		return "AllTheWay", nil
	case "cycle_hire":
		return "CycleHire", nil
	default:
		return "", fmt.Errorf("plan: unknown cycle %q (want none, own_bike or cycle_hire)", cycle)
	}
}
