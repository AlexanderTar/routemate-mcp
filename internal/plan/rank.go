package plan

import (
	"slices"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

// Compound ranking weights, in generalised minutes. They turn time,
// changes, fares and walking into one score so a slower route with
// fewer changes can outrank a faster one.
//
//   - A change costs 8 minutes. Interchange penalties in transport
//     planning (Wardman) cluster around 5 to 10 minutes of in-vehicle
//     time once walking and waiting between platforms are counted; 8 is
//     the middle, favouring direct routes without ruling out a fast
//     change.
//   - One pound costs 5 minutes. At a value of time near 12 pounds an
//     hour (UK WebTAG non-work values), a pound is about five minutes;
//     a two-pound saving offsets ten minutes, enough for a cheaper
//     tube route to beat a faster taxi-like one but not to swamp time.
//   - A walking minute weighs 1.5. Walking is valued around one and a
//     half to twice in-vehicle time (WebTAG, TfL planning); 1.5 keeps
//     short walks cheap while penalising long street legs.
//
// Fares are quoted in pence; unknown fares add nothing to the score.
const (
	changeCostMinutes       = 8.0
	fareCostMinutesPerPound = 5.0
	walkWeight              = 1.5
	// waitWeight values one minute waiting for a later departure than
	// asked for as one generalised minute. Waiting counts minute for
	// minute so a much later but slightly shorter ride does not outrank
	// the closer one; transport planning often values waiting higher,
	// but 1 keeps time primary while the widened merged time spread
	// stays ordered.
	waitWeight = 1.0
	// earlyArrivalGraceMinutes is the buffer an arrive-by-only option
	// may arrive early for free: turning up a few minutes early is a
	// buffer, not waiting. Only earliness past the grace counts, so a
	// seven-minute-early route keeps its place while a three-hour-early
	// one does not outrank an on-time option a minute longer.
	earlyArrivalGraceMinutes = 20.0
)

// optionStats cuts one option to the numbers the compound score ranks
// on: total minutes, walking minutes, changes and fare pounds.
func optionStats(option Option) (duration, walking, changes int, farePounds float64, fareKnown bool) {
	duration = int(option.Arrive.Sub(option.Depart).Round(time.Minute).Minutes())
	if duration < 0 {
		duration = 0
	}
	transit := 0
	for _, leg := range option.Legs {
		if leg.Mode == "walking" {
			walking += leg.DurationMin
		} else {
			transit++
		}
	}
	changes = max(transit-1, 0)
	if option.Fare != nil {
		farePounds, fareKnown = float64(*option.Fare)/100.0, true
	}
	return duration, walking, changes, farePounds, fareKnown
}

// Score rates one usable option in generalised minutes: in-vehicle time
// plus weighted walking, a penalty per change and a penalty per pound.
// Lower wins. Blocked options rank after usable ones whatever their
// score, and unknown fares add no fare penalty.
func Score(option Option) float64 {
	duration, walking, changes, farePounds, _ := optionStats(option)
	inVehicle := max(duration-walking, 0)
	score := float64(inVehicle) + walkWeight*float64(walking) +
		changeCostMinutes*float64(changes) + fareCostMinutesPerPound*farePounds
	return score
}

// windowDistance is the sortClosest distance: arrival distance when
// arriving by a time, departure distance otherwise.
func windowDistance(option Option, window ref.RequestWindow) time.Duration {
	if window.HasArrive {
		return absDuration(option.Arrive.Sub(window.Arrive))
	}
	return absDuration(option.Depart.Sub(window.Depart))
}

// waitingMinutes is the departure delay past the requested depart time.
// Early departures still miss the requested time, so the distance is
// absolute. Merging least-time and least-interchange answers widens the
// time spread, and duration alone would then prefer a much later ride
// that is minutes shorter (leave at 11:00: the 11:55 departure must not
// outrank the 11:02 one on a two-minute shorter ride).
//
// An arrive-by-only window counts earliness past a grace period instead:
// arriving a few minutes early is a buffer, not waiting, so only the
// minutes past earlyArrivalGraceMinutes count. That keeps the required
// fewer-changes cheapest route (Finchley Road to Highbury, Metropolitan plus
// Victoria arriving seven minutes early, stays ahead of an on-time
// Jubilee route a minute longer) while a three-hour-early ride no longer
// outranks an on-time one. Closeness to an arrive-by stays a tiebreak
// through windowDistance below.
func waitingMinutes(option Option, window ref.RequestWindow) float64 {
	if window.HasDepart {
		late := option.Depart.Sub(window.Depart).Minutes()
		if late < 0 {
			late = -late
		}
		return late
	}
	if window.HasArrive {
		early := window.Arrive.Sub(option.Arrive).Minutes()
		if early > earlyArrivalGraceMinutes {
			return early - earlyArrivalGraceMinutes
		}
	}
	return 0
}

// rankedScore is the compound generalised-minutes score plus waiting, so
// ordering stays by score with closeness to the requested time folded in.
// sortClosest below remains only as a tiebreak within the window.
func rankedScore(option Option, window ref.RequestWindow) float64 {
	return Score(option) + waitWeight*waitingMinutes(option, window)
}

// rankLess orders two usable options: an explicit optimise sorts by its
// criterion first with the compound score as the tiebreak; balanced (or
// unset) sorts by score. Closeness to the requested time breaks
// remaining ties.
func rankLess(a, b Option, window ref.RequestWindow, optimise string) bool {
	ad, aw, ac, af, ak := optionStats(a)
	bd, bw, bc, bf, bk := optionStats(b)
	as, bs := rankedScore(a, window), rankedScore(b, window)
	adist, bdist := windowDistance(a, window), windowDistance(b, window)
	switch optimise {
	case "fastest":
		if ad != bd {
			return ad < bd
		}
	case "fewest_changes":
		if ac != bc {
			return ac < bc
		}
	case "least_walking":
		if aw != bw {
			return aw < bw
		}
	case "cheapest":
		switch {
		case ak && bk && af != bf:
			return af < bf
		case ak != bk:
			return ak
		}
	}
	if as != bs {
		return as < bs
	}
	if adist != bdist {
		return adist < bdist
	}
	// Stable fallback: earlier departures first.
	return a.Depart.Before(b.Depart)
}

// sortRanked orders options in place by the ranking above.
func sortRanked(options []Option, window ref.RequestWindow, optimise string) {
	slices.SortStableFunc(options, func(a, b Option) int {
		switch {
		case rankLess(a, b, window, optimise):
			return -1
		case rankLess(b, a, window, optimise):
			return 1
		default:
			return 0
		}
	})
}

// nonTransitModes are legs with no public-transport vehicle: street
// walking and cycling. A cycle-only or walking-only option has no fare
// and a single leg, so it would always take the cheapest and
// fewest-changes bests, spending the kept slots on it instead of the
// fastest public-transport route.
var nonTransitModes = map[string]bool{"walking": true, "cycle": true, "cycle-hire": true}

// hasTransit reports whether the option rides public transport at all.
func hasTransit(option Option) bool {
	for _, leg := range option.Legs {
		if !nonTransitModes[leg.Mode] {
			return true
		}
	}
	return false
}

// bests returns the usable options with the smallest duration, the
// fewest changes and the lowest known fare, computed among the options
// that ride public transport when any do. Each exists at most once;
// when nothing usable exists the sets are empty.
func bests(usable []Option) (fastest, fewest, cheapest *Option) {
	wantTransit := slices.ContainsFunc(usable, hasTransit)
	for i := range usable {
		if wantTransit && !hasTransit(usable[i]) {
			continue
		}
		option := &usable[i]
		duration, _, changes, fare, known := optionStats(*option)
		if fastest == nil {
			fastest = option
		} else if current, _, _, _, _ := optionStats(*fastest); duration < current {
			fastest = option
		}
		if fewest == nil {
			fewest = option
		} else if _, _, current, _, _ := optionStats(*fewest); changes < current {
			fewest = option
		}
		if known {
			if cheapest == nil {
				cheapest = option
			} else if _, _, _, current, _ := optionStats(*cheapest); fare < current {
				cheapest = option
			}
		}
	}
	return fastest, fewest, cheapest
}

// capRanked caps a ranked usable list to maxOptions while always keeping
// the fastest, fewest-changes and cheapest options when they exist,
// then filling the rest by rank. The kept set is emitted in ranked
// order, so the top-scored option stays first. When the three bests
// exceed the cap they all survive: a slower cheaper route is the point,
// not a cap casualty.
func capRanked(ranked []Option, maxOptions int) []Option {
	if maxOptions <= 0 {
		maxOptions = defaultMaxOptions
	}
	if len(ranked) <= maxOptions {
		return ranked
	}
	fastest, fewest, cheapest := bests(ranked)
	keep := map[*Option]bool{}
	for _, best := range []*Option{fastest, fewest, cheapest} {
		if best != nil {
			keep[best] = true
		}
	}
	if len(keep) <= maxOptions {
		for i := range ranked {
			if len(keep) >= maxOptions {
				break
			}
			keep[&ranked[i]] = true
		}
	}
	out := make([]Option, 0, max(len(keep), min(len(ranked), maxOptions)))
	for i := range ranked {
		if keep[&ranked[i]] {
			out = append(out, ranked[i])
		}
	}
	return out
}
