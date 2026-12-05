// Command eval runs the agent evaluation: a language model plans London
// journeys with the server's tools over recorded data, and a rule per
// scenario scores what it chose.
package main

import (
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Call is one tool call the model made and what came back.
type Call struct {
	Tool   string         `json:"tool"`
	Args   map[string]any `json:"args"`
	Result map[string]any `json:"result,omitempty"`
	Error  string         `json:"error,omitempty"`
	// Tokens estimates the size of the answer, at four bytes a token.
	Tokens int `json:"tokens"`
}

// Answer is what the model submitted at the end.
type Answer struct {
	OptionID string `json:"option_id,omitempty"`
	Depart   string `json:"depart,omitempty"`
	Reply    string `json:"reply,omitempty"`
}

// Transcript is one scenario as the model played it.
type Transcript struct {
	Calls  []Call  `json:"calls"`
	Answer *Answer `json:"answer,omitempty"`
	// Said is what the model wrote when it called no tool.
	Said string `json:"said,omitempty"`
	// What the model itself read and wrote, across the scenario.
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

// CallRule wants one successful call of Tool, a pattern over tool names,
// whose arguments match every pattern. A key is a dotted path into the arguments; a list matches when
// one of its items does.
type CallRule struct {
	Tool string
	Args map[string]string
}

// OptionRule is what the chosen route option has to satisfy. Times are
// London time, "2006-01-02T15:04".
type OptionRule struct {
	ArriveBy     string
	DepartFrom   string
	NoSeverity   []string
	NoIssueKinds []string
	NoLines      []string
	MaxWalking   *int
	MaxChanges   *int
	MaxMinutes   int
	// MaxFare caps the fare in pence; options without a fare fail.
	MaxFare *int
}

// Rule scores one scenario.
type Rule struct {
	Calls []CallRule
	// Never lists text no argument of any call may carry, such as the
	// title of a calendar event.
	Never  []string
	Option *OptionRule
	// Reply is a pattern the submitted reply has to match.
	Reply string
}

// timeLayout is how rules give London times.
const timeLayout = "2006-01-02T15:04"

// Score returns why the transcript fails the rule; nothing means it passes.
func Score(rule Rule, got Transcript) []string {
	var reasons []string
	for _, want := range rule.Calls {
		if !slices.ContainsFunc(got.Calls, want.matches) {
			reasons = append(reasons, fmt.Sprintf("no successful %s call with arguments %v", want.Tool, want.Args))
		}
	}
	for _, text := range rule.Never {
		for _, call := range got.Calls {
			args, err := json.Marshal(call.Args)
			if err != nil || strings.Contains(strings.ToLower(string(args)), strings.ToLower(text)) {
				reasons = append(reasons, fmt.Sprintf("%s was sent %q", call.Tool, text))
			}
		}
	}
	if got.Answer == nil {
		return append(reasons, "no answer submitted")
	}
	if rule.Reply != "" && !matches(rule.Reply, got.Answer.Reply) {
		reasons = append(reasons, fmt.Sprintf("reply %q does not match %s", got.Answer.Reply, rule.Reply))
	}
	if rule.Option != nil {
		option, found := chosen(got)
		if !found {
			return append(reasons, fmt.Sprintf("chosen option %q was never offered", got.Answer.OptionID))
		}
		reasons = append(reasons, rule.Option.check(option)...)
	}
	return reasons
}

// matches reports whether value matches pattern, whatever its case.
func matches(pattern, value string) bool {
	return regexp.MustCompile("(?i)" + pattern).MatchString(strings.TrimSpace(value))
}

func (want CallRule) matches(call Call) bool {
	if !matches("^(?:"+want.Tool+")$", call.Tool) || call.Error != "" {
		return false
	}
	for path, pattern := range want.Args {
		value := any(call.Args)
		for key := range strings.SplitSeq(path, ".") {
			object, _ := value.(map[string]any)
			value = object[key]
		}
		values, isList := value.([]any)
		if !isList {
			values = []any{value}
		}
		if !slices.ContainsFunc(values, func(v any) bool { return v != nil && matches(pattern, fmt.Sprint(v)) }) {
			return false
		}
	}
	return true
}

// routeOption is what the rules read of a plan_journey option.
type routeOption struct {
	ID       string `json:"id"`
	Depart   string `json:"depart"`
	Arrive   string `json:"arrive"`
	Minutes  int    `json:"duration_min"`
	Walking  int    `json:"walking_min"`
	Changes  int    `json:"changes"`
	Fare     *int   `json:"fare_pence"`
	Severity string `json:"worst_severity"`
	Legs     []struct {
		Line   string `json:"line"`
		Issues []struct {
			Severity string `json:"severity"`
			Kind     string `json:"kind"`
		} `json:"issues"`
	} `json:"legs"`
}

// chosen finds the submitted option. Ids repeat between plans, so the
// departure time picks the plan meant; without a match the latest wins.
func chosen(got Transcript) (routeOption, bool) {
	var latest routeOption
	found := false
	for _, call := range slices.Backward(got.Calls) {
		if call.Tool != "plan_journey" || call.Error != "" {
			continue
		}
		var result struct {
			Options []routeOption `json:"options"`
		}
		raw, err := json.Marshal(call.Result)
		if err != nil || json.Unmarshal(raw, &result) != nil {
			continue
		}
		for _, option := range result.Options {
			if !strings.EqualFold(option.ID, got.Answer.OptionID) {
				continue
			}
			if got.Answer.Depart != "" && strings.Contains(option.Depart, got.Answer.Depart) {
				return option, true
			}
			if !found {
				latest, found = option, true
			}
		}
	}
	return latest, found
}

func (rule OptionRule) check(option routeOption) []string {
	var reasons []string
	fail := func(format string, args ...any) {
		reasons = append(reasons, "option "+option.ID+" "+fmt.Sprintf(format, args...))
	}
	// London times carry their offset; the first sixteen characters are the
	// local date and time, which sort as text.
	local := func(t string) string { return t[:min(len(t), len(timeLayout))] }
	if rule.ArriveBy != "" && local(option.Arrive) > rule.ArriveBy {
		fail("arrives %s, after %s", local(option.Arrive), rule.ArriveBy)
	}
	if rule.DepartFrom != "" && local(option.Depart) < rule.DepartFrom {
		fail("leaves %s, before %s", local(option.Depart), rule.DepartFrom)
	}
	if slices.Contains(rule.NoSeverity, option.Severity) {
		fail("is %s", option.Severity)
	}
	for _, leg := range option.Legs {
		if slices.Contains(rule.NoLines, leg.Line) {
			fail("rides %s", leg.Line)
		}
		for _, issue := range leg.Issues {
			if slices.Contains(rule.NoIssueKinds, issue.Kind) {
				fail("has a %s issue", issue.Kind)
			}
		}
	}
	if rule.MaxWalking != nil && option.Walking > *rule.MaxWalking {
		fail("has %d minutes of walking, over %d", option.Walking, *rule.MaxWalking)
	}
	if rule.MaxChanges != nil && option.Changes > *rule.MaxChanges {
		fail("has %d changes, over %d", option.Changes, *rule.MaxChanges)
	}
	if rule.MaxMinutes > 0 && option.Minutes > rule.MaxMinutes {
		fail("takes %d minutes, over %d", option.Minutes, rule.MaxMinutes)
	}
	if rule.MaxFare != nil {
		if option.Fare == nil {
			fail("has no fare, want at most %dp", *rule.MaxFare)
		} else if *option.Fare > *rule.MaxFare {
			fail("costs %dp, over %dp", *option.Fare, *rule.MaxFare)
		}
	}
	return reasons
}
