# Cold-cache plan_journey timings and request counts

Measured on 2026-12-03 against the live API with an empty in-process cache, timing one
`plan_journey` call (leaving now) through the MCP server.

Three builds are compared:

| Build | What changed |
|---|---|
| A | Bus stop pairs looked up one after another |
| B | Stop pairs and route sequences looked up several at a time |
| C | Places looked up together; no requests that cannot add an issue |

The API's own edge cache makes a second request for the same trip much faster, whichever
build sends it (one King's Cross to Canary Wharf trip ran in 2.7 s on A and 1.2 s on B once
others had asked for it). So whole-plan times below come from trips nobody had asked for yet,
given to the builds in turn. The trips differ, so treat single figures as noisy: upstream
latency alone once added 11 s to one request.

## Where it started

King's Cross to Canary Wharf, first request of the day, build A: **18.1 s**, of which 21
sequential stop-pair lookups took about 10 s.

## A against B

| Trip | Build | Whole plan | Stop pairs | Time spent on stop pairs |
|---|---|---|---|---|
| SE15 5BA to E8 3DL | A | 30.3 s | 35 | 23.7 s |
| SW16 6RT to E3 4PX | A | 19.7 s | 58 | 13.8 s |
| W3 6LJ to SW11 1TG | A | 21.1 s | 46 | 15.2 s |
| NW9 5XT to W12 8QT | A | 24.1 s | 54 | 16.4 s |
| N17 9TA to NW10 4UX | B | 10.5 s | 60 | 2.4 s |
| SE18 6HQ to N16 7UE | B | 13.4 s | 55 | 3.3 s |
| E17 7JN to SE6 4AA | B | 12.5 s | 60 | 3.1 s |
| CR4 3NF to SE22 8HF | B | 11.7 s | 52 | 1.6 s |

## B against C

Fresh trips, bus-heavy, postcode to postcode:

| Trip | Build | Whole plan | Requests | Stop pairs |
|---|---|---|---|---|
| E6 3PH to NW6 2LJ | B | 9.8 s | 113 | 71 |
| N14 5BP to SE5 8TR | B | 13.2 s | 103 | 71 |
| E10 5LG to W6 9JU | B | 27.4 s (11 s was one slow upstream request) | 87 | 55 |
| SW19 8LB to E15 4LZ | C | 7.0 s | 41 | 5 |
| W5 4UA to SE8 4RJ | C | 7.0 s | 34 | 2 |
| E11 1PF to SW6 7ST | C | 8.3 s | 28 | 1 |
| SE23 3HZ to NW5 2HB | C | 9.5 s | 34 | 3 |
| SW17 0BD to E2 9PA | C | 5.0 s | 26 | 2 |
| TW7 4EP to SE1 5TY | C | 8.1 s | 28 | 1 |

All six cold plans on C finished in under 10 s.

## Requests per plan

The same trip on both builds. "Warm" is a second identical call straight after the first.

| Trip | Cold, B | Cold, C | Warm, B | Warm, C | Bus and crowding issues |
|---|---|---|---|---|---|
| SE15 5BA to E8 3DL | 65 | 24 | 5 | 0 | 1, identical |
| N17 9TA to NW10 4UX | 98 | 32 | 17 | 1 | 19, identical |
| SE18 6HQ to N16 7UE | 86 | 25 | 13 | 0 | 10, identical |
| CR4 3NF to SE22 8HF | 99 | 28 | 10 | 0 | 1, identical |

At 500 requests a minute for one key, 24 to 41 requests a cold plan is about 12 to 20 cold
bus-heavy plans a minute, up from about five.

What went:

- **Stop pairs with nothing closed.** The closure feed names the pair of each closed stop, so
  other pairs cannot add an issue and are not looked up. Checked against the live feed: for
  all 264 closed stops it named the stop's own pair (237) or the stop belonged to none (27).
  Single stops that a route does not list are still looked up.
- **Live crowding at bus stops.** There is none; each request answered "not found", which was
  not cached, so it was repeated for every leg and again on every call.
- Stop pairs shared between options were already looked up once per plan.

## Compound ranking (2026-12-04)

With no optimise, balanced or cheapest the planner now asks for LeastTime
and LeastInterchange together (plus LeastWalking when walking is a stated
concern), then merges without repeat routes. Each journey call goes through
the same cached client, limiter and caller budget as a single call.

Journey calls per cold plan, before and after:

| Plan | Before | After |
|---|---|---|
| No optimise, balanced or cheapest | 1 journey call | 2 journey calls (3 with a walking concern) |
| Explicit fastest, fewest_changes or least_walking | 1 journey call | 1 journey call, unchanged |

A postcode to postcode plan made three journey requests before (two place
lookups plus the plan); it makes four after (two lookups plus two plan
calls). Against the C totals above (24 to 41 requests a cold plan), that is
about 25 to 42, still about 12 to 20 cold bus-heavy plans a minute. The
extra is bounded to one or two journey calls; enrichment runs once over the
merged options, and the line status fetch already asks for every rail line,
so only bus route sequences for newly seen bus lines can add anything.

Compound ranking weights (generalised minutes): a change costs 8 minutes,
one pound costs 5 minutes, a walking minute weighs 1.5, waiting a minute
for a later departure costs 1 minute, and arriving early past a 20-minute
grace costs 1 minute a minute. The reasoning is with the weights in code:
interchange penalties cluster around 5 to 10 minutes (Wardman), a pound
is about five minutes near 12 pounds an hour (WebTAG), walking is valued
around one and a half times in-vehicle time, and departure delay counts
minute for minute so a much later but slightly shorter ride does not
outrank the closer one. Arrive-by-only windows count only earliness past
the grace: arriving a few minutes early is a buffer, and penalising it
minute for minute drops the fewer-changes cheapest Highbury route
(seven minutes early); closeness to an arrive-by stays a tiebreak.
Bests are computed among public-transport options when any exist, so a
cycle-only or walking-only option with no fare and a single leg does not
spend the fastest, fewest-changes and cheapest kept slots.

## What remains

- A postcode to postcode plan makes four journey requests: one to find each place, now sent
  together, then the two plan calls, which need both answers. Together they are still the
  largest share of the time.
- The line status request for the trip window and the bus route sequences follow.
- The API accepts several ids in one stop-point request. It is not used: one unknown id fails
  the whole request, a child id comes back as its parent, and answers would be cached per set
  of ids instead of per stop. With so few pairs left to look up it would save little.
