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

The runner sets `RUNTIME_FALLBACK_ISOLATED_DB=1` for the harness and its two
started-recovery controls. Without that exact opt-in, all three tests skip
before opening a database or creating fixtures, including in the normal CI Go
suite. The production sweep SQL writes across the whole table: never set this
flag on a database shared with other test packages. The runner does not create
isolation; supplying a dedicated database is the caller's responsibility.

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
  The started-recovery stage then follows those exact unfinished rows through
  termination and retry; provider execution remains simulated.
- `below_a_stable_better_entry` counts wrong-order claims after a better machine
  has been usable for the configured stability period plus two sweeps. Claims
  during recovery hysteresis appear only in `below_a_live_better_entry`.
- `losses` and `restarts` expose missing samples. Ordered fallback must cover
  every outage, have zero stranded and wrong-order claims, and stay within the
  bound derived from production detection and simulation polling intervals.

Keep the Git SHA, command, seed count and nine summary lines with a replay.
This does not establish live Drain/Resume or continuation of running tasks.

## Started-run recovery

For ordered fallback, the replay continues the unfinished rows after the hour.
It translates only fixture heartbeat/start timestamps into database time and
calls the production `FailTasksForOfflineRuntimes` service boundary (the offline
sweeper stage) at 3 hours minus 30 seconds, then 3 hours plus 30 seconds.
The first checkpoint must keep the parents running; the second invokes
`HandleFailedTasks`, including its real retry creation. A separate control runs
the `FailStaleTasks` backstop with its production timeout parameters.

The retry's real `fire_at` delay is retained in the time calculation. Service
Now is parked ahead of SQL now to prevent other retries becoming eligible by
wall-clock accident; only the selected child's deadline is translated to due.
Promotion, claim, claim-bound start and completion use production services.
The completion payload is synthetic: no provider process is launched.

Each original unfinished run is classified as completed elsewhere, failed
without retry, stuck (including a retry on the lost runtime), or run twice
(multiple retry children or acceptance of the old claim). Ordered fallback
requires all its unfinished rows to complete elsewhere exactly once in this
queue-level model. An explicit retry-disabled control must fail without retry.
Repeated sweeps must not emit the same terminal parent again.

`started-recovery restart(median/worst)` uses the simulated schedule: 3-hour
grace + one 30-second sweep + actual retry delay + one 30-second poll +
10-second preparation. This is a conservative scheduled restart time, not
wall-clock performance. It excludes provider startup and does not prove absence
of external side effects from an old process surviving a network partition.
There are no unfinished rows in the flapping scenario, so its recovery latency
is `n/a`. The runner requires all three recovery summaries as well as the
original nine comparisons; its shell guard now runs in CI's `script-checks`.
