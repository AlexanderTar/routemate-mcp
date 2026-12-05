package tfltest

import (
	"slices"
	"strings"
)

// BakerlooOrder is the Bakerloo stop order south to north used to place
// explicit legs against section closures in check tests: the southern
// terminus, a southern stop below the weekend closure, the closure's own
// stops, and the northern terminus.
var BakerlooOrder = []string{
	"940GZZLUEAC", "940GZZLUBST", "940GZZLUQPS", "940GZZLUKSL",
	"940GZZLUWJN", "940GZZLUHSN", "940GZZLUSGP", "940GZZLUHAW",
}

// CentralBranches holds two branch sequences for a two-branch line used
// to place explicit legs: no stop appears on both branches, so a leg
// whose ends sit on different branches shares no branch with itself.
var CentralBranches = [][]string{
	{"940GZZLUCB1", "940GZZLUCB2", "940GZZLUCB3", "940GZZLUCB4"},
	{"940GZZLUCB5", "940GZZLUCB6", "940GZZLUCB7", "940GZZLUCB8"},
}

// RouteSequenceAnswer serves the line's stop order in travel order for
// the requested direction. Bakerloo answers one sequence; central
// answers one sequence per branch. Other lines answer unknown like a
// missing feed.
func RouteSequenceAnswer(path string) string {
	lower := strings.ToLower(path)
	var branches [][]string
	switch {
	case strings.Contains(lower, "/line/bakerloo/route/sequence/"):
		branches = [][]string{BakerlooOrder}
	case strings.Contains(lower, "/line/central/route/sequence/"):
		branches = CentralBranches
	default:
		return `{"httpStatusCode":404}`
	}
	sequences := make([]string, 0, len(branches))
	for _, branch := range branches {
		order := slices.Clone(branch)
		if strings.HasSuffix(lower, "/inbound") {
			slices.Reverse(order)
		}
		stops := make([]string, 0, len(order))
		for _, id := range order {
			stops = append(stops, `{"id":"`+id+`"}`)
		}
		sequences = append(sequences, `{"stopPoint":[`+strings.Join(stops, ",")+`]}`)
	}
	return `{"stopPointSequences":[` + strings.Join(sequences, ",") + `]}`
}
