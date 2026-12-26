# Runtime fallback replay

The existing `TestRuntimeFallbackHarness` runs the production fallback planner,
move transaction and `ClaimTaskForRuntime` against Postgres. A deterministic
clock simulates one hour per seed, three machines and task arrivals. It does
not invoke installed agent CLIs or touch a running workspace.

With Go 1.26.9, Bash and a **disposable** Postgres database:

```bash
export DATABASE_URL='postgres://test:test@localhost:5432/fallback_test?sslmode=disable'
(cd server && go run ./cmd/migrate up)
RUNTIME_FALLBACK_TRIALS=10 bash scripts/runtime-fallback-harness.sh
```

Use a pgvector-enabled Postgres image, such as `pgvector/pgvector:pg17`, for
the repository migrations. The runner does not create, reset or migrate a DB.
It refuses a skipped DB test even if `go test` exits zero, disables test caching
and requires all nine summaries. `bash scripts/runtime-fallback-harness.test.sh`
checks this receipt guard without a database.

Each scenario (first machine lost, first two lost, first machine flapping) runs
with the ordered fallback, no fallback, and a modeled shared queue. Only the
first two use product claims; the shared queue is a comparison model.

- `restart(median/worst)` measures simulated machine loss to the first start
  elsewhere, including stale-heartbeat detection, sweep, polling and preparation.
  It is not wall-clock latency. Wake notifications and real provider startup are
  not simulated. Seeds are `1..RUNTIME_FALLBACK_TRIALS` (default two).
- `stranded` counts arrivals that never started by the end of the hour. This is
  the historical “tasks lost” measure, **not** proof of successful completion.
- `unfinished_started` separately counts starts still unfinished at the end;
  running-task failure/retry and provider execution are outside this simulation.
- `below_a_stable_better_entry` counts wrong-order claims after a better machine
  has been usable for the configured stability period plus two sweeps. Claims
  during recovery hysteresis appear only in `below_a_live_better_entry`.
- `losses` and `restarts` expose missing samples. Ordered fallback must cover
  every outage, have zero stranded and wrong-order claims, and stay within the
  bound derived from production detection and simulation polling intervals.

Keep the Git SHA, command, seed count and nine summary lines with a replay.
This does not establish live Drain/Resume or continuation of running tasks.
