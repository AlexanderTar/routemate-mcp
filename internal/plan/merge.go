package plan

import "strings"

// routeKey identifies one route across journey answers: the modes,
// lines and interchange stops in travel order. Times are left out, so
// the same bus or tube route departing minutes apart still matches.
// Station ids name the interchanges where they exist; street legs fall
// back to their stop names.
func routeKey(option Option) string {
	parts := make([]string, 0, len(option.Legs))
	for _, leg := range option.Legs {
		from := leg.From
		if from == "" {
			from = leg.BoardingStop
		}
		to := leg.To
		if to == "" {
			to = leg.AlightingStop
		}
		parts = append(parts, strings.Join([]string{leg.Mode, leg.Line, from, to}, "|"))
	}
	return strings.Join(parts, ";")
}
