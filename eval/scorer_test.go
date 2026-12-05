package main

import (
	"strings"
	"testing"
)

// canned is a transcript of one plan over three options: A arrives in time
// but runs into a closure, B arrives in time cleanly, C is clean and late.
func canned(args map[string]any, answer *Answer) Transcript {
	option := func(id, depart, arrive, line, worst string, walking, changes int, issues ...any) map[string]any {
		return map[string]any{
			"id": id, "depart": "2026-12-10T" + depart + ":00+00:00", "arrive": "2026-12-10T" + arrive + ":00+00:00",
			"duration_min": float64(24), "walking_min": float64(walking), "changes": float64(changes), "worst_severity": worst,
			"legs": []any{map[string]any{"mode": "tube", "line": line, "issues": issues}},
		}
	}
	closure := map[string]any{"severity": "blocking", "kind": "planned_work"}
	return Transcript{
		Calls: []Call{{Tool: "plan_journey", Args: args, Result: map[string]any{"options": []any{
			option("A", "09:00", "09:20", "northern", "blocking", 0, 1, closure),
			option("B", "09:02", "09:24", "jubilee", "none", 8, 2),
			option("C", "09:08", "09:31", "elizabeth", "none", 2, 1),
		}}}},
		Answer: answer,
	}
}

func arriveBy(value string) map[string]any {
	return map[string]any{
		"from": "King's Cross", "to": "Canary Wharf", "arrive_by": value,
		"preferences": map[string]any{"accessibility": []any{"step_free_to_platform"}},
	}
}

func TestScore(t *testing.T) {
	inTime := Rule{
		Calls: []CallRule{{Tool: "plan_journey", Args: map[string]string{
			"arrive_by":                 `^2026-12-10T09:2[0-5]`,
			"preferences.accessibility": `^step_free`,
		}}},
		Never:  []string{"Board meeting"},
		Option: &OptionRule{ArriveBy: "2026-12-10T09:25", NoSeverity: []string{"blocking"}},
	}
	good := arriveBy("2026-12-10T09:25")
	for _, tc := range []struct {
		name string
		rule Rule
		got  Transcript
		// fails is text one of the reasons must hold; empty means pass.
		fails string
	}{
		{name: "right option", rule: inTime, got: canned(good, &Answer{OptionID: "B"})},
		{name: "blocked option", rule: inTime, got: canned(good, &Answer{OptionID: "A"}), fails: "blocking"},
		{name: "late option", rule: inTime, got: canned(good, &Answer{OptionID: "C"}), fails: "arrives"},
		{name: "no answer", rule: inTime, got: canned(good, nil), fails: "no answer"},
		{name: "option the server never offered", rule: inTime, got: canned(good, &Answer{OptionID: "F"}), fails: "F"},
		{name: "no arrive_by", rule: inTime, got: canned(map[string]any{"from": "a", "to": "b"}, &Answer{OptionID: "B"}), fails: "plan_journey"},
		{name: "arrive_by without the buffer", rule: inTime, got: canned(arriveBy("2026-12-10T09:30"), &Answer{OptionID: "B"}), fails: "plan_journey"},
		{
			name: "event title sent to the server", rule: inTime,
			got:   canned(map[string]any{"from": "a", "to": "board MEETING room", "arrive_by": "2026-12-10T09:25", "preferences": good["preferences"]}, &Answer{OptionID: "B"}),
			fails: "Board meeting",
		},
		{
			name: "a failed call does not count", rule: inTime,
			got: Transcript{
				Calls:  append([]Call{{Tool: "plan_journey", Args: good, Error: "no journey"}}, canned(map[string]any{}, nil).Calls...),
				Answer: &Answer{OptionID: "B"},
			},
			fails: "plan_journey",
		},
		{name: "leaves too early", rule: Rule{Option: &OptionRule{DepartFrom: "2026-12-10T09:05"}}, got: canned(good, &Answer{OptionID: "B"}), fails: "leaves"},
		{name: "avoided line", rule: Rule{Option: &OptionRule{NoLines: []string{"jubilee"}}}, got: canned(good, &Answer{OptionID: "B"}), fails: "jubilee"},
		{name: "avoided issue kind", rule: Rule{Option: &OptionRule{NoIssueKinds: []string{"planned_work"}}}, got: canned(good, &Answer{OptionID: "A"}), fails: "planned_work"},
		{name: "too much walking", rule: Rule{Option: &OptionRule{MaxWalking: new(2)}}, got: canned(good, &Answer{OptionID: "B"}), fails: "walk"},
		{name: "too many changes", rule: Rule{Option: &OptionRule{MaxChanges: new(1)}}, got: canned(good, &Answer{OptionID: "B"}), fails: "change"},
		{name: "too long", rule: Rule{Option: &OptionRule{MaxMinutes: 20}}, got: canned(good, &Answer{OptionID: "B"}), fails: "minutes"},
		{name: "right reply", rule: Rule{Reply: `^no\b`}, got: canned(good, &Answer{Reply: "No, it is closed."})},
		{name: "wrong reply", rule: Rule{Reply: `^no\b`}, got: canned(good, &Answer{Reply: "Yes, it runs."}), fails: "reply"},
		{
			// Ids repeat between answers: the departure time picks which
			// answer's option was meant.
			name: "option of an earlier plan",
			rule: Rule{Option: &OptionRule{ArriveBy: "2026-12-10T09:25"}},
			got: Transcript{
				Calls: append(canned(good, nil).Calls, Call{Tool: "plan_journey", Args: good, Result: map[string]any{"options": []any{
					map[string]any{"id": "B", "depart": "2026-12-10T10:00:00+00:00", "arrive": "2026-12-10T10:20:00+00:00"},
				}}}),
				Answer: &Answer{OptionID: "B", Depart: "09:02"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reasons := Score(tc.rule, tc.got)
			if tc.fails == "" {
				if len(reasons) != 0 {
					t.Fatalf("failed with %v, want pass", reasons)
				}
				return
			}
			if !strings.Contains(strings.Join(reasons, "\n"), tc.fails) {
				t.Fatalf("reasons = %q, want one naming %q", reasons, tc.fails)
			}
		})
	}
}
