### runtime-pause · Pause a runtime or machine: keep running work, take no new work, resume later

- **Status:** delivered
- **Verdict:** public
- **PR:** #107
- **Related PRs:** #109. Web controls and queued-run pause reasons.
- **Gap:** A runtime is only online or offline. To keep new work off a machine, its owner has to stop the daemon, which also ends or orphans the runs in progress, or rebind every agent by hand.
- **Reproduce:** Send `PATCH /api/runtimes/{id}` with `{"paused": true}` for a runtime with one running and one queued task. At the pin the field is ignored and the next claim takes the queued task. `TestPausedRuntimeKeepsRunningWorkAndTakesNoNewWork` fails without the claim fence, and `TestSweepsKeepWorkWaitingForPausedRuntime` fails when the offline sweeps ignore the pause. `GET /api/runtimes/{id}/shutdown-state`, which tells whether a paused machine is free to shut down, does not exist at the pin; `TestMachineShutdownStateCountsTheWholeMachine` covers it.
- **Retire when:** Upstream has a per-runtime state that stops new claims without touching running work, and the same test passes on it.
- **Rollback:** Resume every paused runtime, then revert the PR and run migrations 990013 and 990010 down, which drop the three columns. Queued work on a runtime that is still paused becomes claimable again.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/4123; lacks: equivalent machine pause control and queued-run reason.
