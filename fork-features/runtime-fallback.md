### runtime-fallback · Ordered runtime fallback: an agent lists runtimes in order and moves to the first usable one

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** An agent is bound to one runtime. When that machine is offline or paused, its queued tasks wait until someone changes the runtime by hand.
- **Reproduce:** Bind an agent to a runtime, queue a task and take the runtime offline. At the pin nothing changes and nothing is recorded. `TestRuntimeFallbackFollowsTheOrder` and `TestRuntimeFallbackLogOnlyPlan` fail without the sweep stage.
- **Retire when:** Upstream moves an agent along an ordered list with settings per entry, and the same tests pass on it.
- **Rollback:** Unset `runtime_fallback_enabled` in the workspace settings to go back to recording only. To remove it, revert the PRs and run migrations 990012 and 990011 down, which drops the order, its settings and the move history. Every agent stays on the runtime it has at that moment.
