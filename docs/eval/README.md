# Agent evaluation

`eval/` plays seventeen fixed tasks (a calendar arrival, a time window, step-free travel, weekend
works, a bus diversion, an address destination, Christmas Day and others) over recorded data. A
language model drives the six tools in-process, with the clock fixed per task, then submits an
answer that a rule-based scorer checks: which calls it made, which option it chose, and what it
said. Run it with `go run -C eval . -models <ids> -runs <n>`; it needs an OpenCode key in
`OPENCODE_API_KEY` and talks only to OpenCode's Go endpoint.

Reports in this folder: this one, and [cold-plan-timings.md](cold-plan-timings.md) for live
request counts and speed.

Note: this eval ran before the final description changes, so its quoted tool text predates them.

## Added later: a calendar venue with a business name

The task gives a calendar event at "Gymboree O2 Centre, London" and asks for a route from King's
Cross St. Pancras that arrives 10 minutes early. Place search finds nothing under that name, so it
passes only if the venue still resolves. It runs over a journey to the O2 Centre stop recorded on
2026-12-05.

deepseek-v4.1-flash, 3 runs on 2026-12-05: **3 / 3**, none errored. 27 tool calls, 8 refused; plan
answers averaged 958 tokens, 1,137 at most; 187 k tokens read and 17 k written. `plan_journey`
took the venue name as given in two runs. The third looked places up first and then explored well
past the question: all 8 refused calls were its own, for vague text ("Gymboree", "station") or
places the recordings do not hold.

## Result: deepseek-v4.1-flash, 3 runs of each task, before and after tuning

"Before" is the tool descriptions before tuning. "After" is the tuned descriptions, which also
carry the faster, leaner plan lookups. Both ran on 2026-12-03 over the same recordings.

| | Before | After |
|---|---|---|
| Score | 44 / 45 | **45 / 45** |
| Tool calls | 398 | 249 |
| Calls the server refused | 26 | 12 |
| `plan_journey` calls asking for `detail=detailed` | 88 of 128 | 6 of 92 |
| Answer tokens for `plan_journey`, average and largest | 1,586 and 4,020 | 1,316 and 2,299 |
| Tokens read and written | 2.62 M and 169 k | 1.84 M and 132 k |
| Runs that errored | 0 | 0 |

The one miss before was `next-departure`: asked for the whole minutes to the next train at
11:23:30 with a train due at 11:24, the model said 0. The scorer wants 1. Both are defensible
readings of the question, so this is a flaw in the task, not in the tools. It is left as run
rather than rescored after the fact; the task should accept either.

What changed in the descriptions, each from a refused call or a wrong answer
seen in the first baseline below:

- `plan_journey` says it takes names, postcodes and addresses itself, that each leg already
  carries its closures, delays, diversions, lift faults and road works (so no separate status
  check), and that issue text can apply only at some hours. The `detail` field says to leave it
  unset unless the user wants every stop. Detailed answers fell from most calls to a few, which
  is where the long answers came from.
- `get_line_status` says its `affected` entries give the two ends of a section with every
  station between them affected, and that bus and National Rail need line ids.
- `find_places` says what to pass for hire docks; `check_route` says to copy the route token
  exactly; `get_station_access` points step-free journeys to the plan preference.

Refused calls that remain: places the model typed as a vague name that cannot be found (5, down
from 12), and one mis-copied route token.

## First baseline (before the fixes below), other models

Before settling on that model, the same tasks ran on three others, 2 runs each, with the
descriptions as in "before" above:

| Model | Score | Refused calls | `plan_journey` answer, average and largest |
|---|---|---|---|
| claude-haiku-5-5 | 30 / 30 | 2 of 63 | 1,227 and 2,251 tokens |
| gpt-6-luna | 28 / 30 | 8 of 96 | 1,448 and 2,315 tokens |
| grok-4.7 | 19 / 19 completed | 24 of 314 | 1,323 and 2,308 tokens |

Eleven grok runs were not completed: the testing key ran out of its five-hour allowance
(HTTP 402). They are not counted as failures. No after-run was made for these models.

The two gpt misses: one answered with the right text but never submitted an option id, and one
read `get_line_status` wrongly (a section end station listed as affected, when every station
in between is too), which the description change above addresses.

## Faults in the harness found and fixed along the way

- The endpoint refuses requests without a session header; one is now sent per conversation.
- A first baseline scored grok 16 of 28. That was mostly the harness: a bus diversion task whose
  recording was wrong (the diversion on one bus line runs one way only, so the model that said
  "no" was right), too few stations in the place gazetteer, and a limit of eight turns. All
  three were fixed and the baseline rerun.
- A hire-dock task expected the wrong count.
- The Christmas Day task had no line status recording, so the closures it asks about were
  invisible; recorded now.

## How the models coped with the answer length

Answer-token figures are estimates at four bytes per token, the same measure
the guard test enforces. A concise plan answer is capped at 8,000 bytes (about
2,000 tokens estimated), and the cap is enforced in code: an over-long answer
drops options, then notes, then the least severe non-blocking issues, keeping
closures that block travel; when blocking closures alone exceed the cap the
answer stays over budget rather than dropping what blocks travel.
`detail=detailed` answers are outside the cap: they carry
everything the user asked for. The largest concise answer seen before
enforcement was 2,299 estimated tokens, and every model on
every task completed with the long ones in context. The 4,020-token maximum
before tuning was a `detail=detailed` request.

## Note on using OpenCode Go

OpenCode's Go plan documents itself as designed for OpenCode and other coding agents. This eval
is a test client of that endpoint on a testing key, with its own user agent and one session id
per conversation; it makes a few hundred requests per run.
