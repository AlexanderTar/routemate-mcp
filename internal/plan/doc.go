// Package plan turns backend journey results into route options with every
// known issue on each leg: it maps caller preferences onto planner
// parameters, fans enrichment out across the issue feeds in parallel,
// validates options against closures and the requested window, and notes
// closures the planner silently routed around.
package plan
