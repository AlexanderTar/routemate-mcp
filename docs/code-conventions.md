# Code conventions

## Cache merge: recheck inside the singleflight flight

`Client.Get` (`internal/tfl/client.go`) serves fresh cache entries and merges
concurrent identical misses with `singleflight`. A caller that misses the
cache just before the leader's flight stores its result, but reaches
`group.Do` only after that flight ends, would start a second upstream call.
In production that spends TfL quota on a response that is already cached
and fresh.

- Never check the cache only before `group.Do`. Every new flight must check
  the cache again first (`c.cache.lookup` with `c.clock.Now()`); on a fresh
  hit, count a hit and return the cached `Response` without calling `fetch`.
- Never hold `cache.mu` across `group.Do`: it serialises every miss behind
  the upstream call and blocks the cache. The store already happens inside
  the flight function, so waiters are released after the entry is stored;
  the recheck closes the remaining miss-then-Do window.

Deterministic reproduce (fails before the fix, passes after, no load needed):

```sh
go test -race -count=1 -run 'TestCacheLateMissAfterFlightSeesStoredEntry$' ./internal/tfl/
```

The test pauses one caller between its outer cache miss and `group.Do`
while a leader completes and stores, then releases it: without the
in-flight recheck the late caller starts a second upstream call
(`made 2 upstream calls, want 1`) every run; with the fix it sees the
stored entry (same `RetrievedAt`).

Probabilistic reproduce with the original test (needs load). Without load
it passes even on the old code at `-count=200` for `-cpu 1`, `2` and `8`.
Start CPU load first, either twice as many busy processes as CPUs or the
full suite running in parallel, then:

```sh
pids=""
for i in $(seq $((2 * $(getconf _NPROCESSORS_ONLN)))); do yes > /dev/null & pids="$pids $!"; done
go test -race -count=1000 -cpu 2 -run 'TestCacheMergesConcurrentMisses$' ./internal/tfl/
go test -race -count=1000 -cpu 8 -run 'TestCacheMergesConcurrentMisses$' ./internal/tfl/
eval "kill $pids"
```

Under load, the old code fails a handful of times in 1000 (a few
`made 2 upstream calls, want 1` failures at `-cpu 2` and `-cpu 8`); the
fixed code passes.

Trap: at `-cpu 1`, or with a low `-count` in isolation (e.g. `-count=30`
with no load), the window rarely opens and the old code passes, so a short
isolated run of the original test proves nothing. Use the deterministic
test, or `-count=1000` at `-cpu 2` and `-cpu 8` under `-race` with load.

## Flaky tests from random fixtures

A test that "tampers" with a random value by writing a fixed character can
be a no-op when the random value already holds that character (for example
replacing the first base64url character of a minted token id with `"A"`:
a 1-in-64 no-op, so `Lookup` accepts the untampered token). The same
applies to any fixed replacement into a random signature or nonce.

- Always change the value: flip the character to a different one (if it is
  `"A"` write `"B"`, else write `"A"`), or flip a bit of the decoded
  bytes, and assert the tampered input differs from the original.
- Reproduce with a high count: `go test -race -count=300
  -run 'TestRouteTokenTamperRejected$' ./internal/plan/` fails a few
  times in 300 before the fix; the fixed test must pass at `-count=2000`.
