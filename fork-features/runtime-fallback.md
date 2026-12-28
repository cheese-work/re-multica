### runtime-fallback · Ordered runtime fallback: an agent lists runtimes in order and moves to the first usable one

- **Status:** delivered
- **Verdict:** public
- **PR:** #114
- **Related PRs:** #119, #120, #123, #124, #125, #130, #135, #139. Ordered-runtime API and editor, manual moves, per-entry settings, usage display and web machine drain.
- **Gap:** An agent is bound to one runtime. When that machine is offline or paused, its queued tasks wait until someone changes the runtime by hand.
- **Reproduce:** Bind an agent to a runtime, queue a task and take the runtime offline. At the pin nothing changes and nothing is recorded. `TestRuntimeFallbackFollowsTheOrder` and `TestRuntimeFallbackLogOnlyPlan` fail without the sweep stage. `GET /api/agents/{id}/tool-use`, which counts the skills and MCP servers of the agent's last 20 runs for the same agent page, does not exist at the pin; `TestAgentToolUseCountsRuns` covers it. `POST /api/runtimes/{id}/drain`, which pauses a machine and hands its runs to the backups, does not exist at the pin; `TestDrainHandsARunToTheBackupMachine` covers it, and `TestDrainMovesOnlyTheRunItIsAskedFor` covers moving one run with `task_id`.
- **Retire when:** Upstream moves an agent along an ordered list with settings per entry, and the same tests pass on it.
- **Rollback:** Unset `runtime_fallback_enabled` in the workspace settings to go back to recording only. To remove it, revert the PRs and run migrations 990012 and 990011 down, which drops the order, its settings and the move history. Every agent stays on the runtime it has at that moment.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/12114; lacks: merged ordered runtime fallback, per-entry controls and web machine drain.
