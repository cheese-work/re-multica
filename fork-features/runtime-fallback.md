### runtime-fallback · Ordered runtime fallback: an agent lists runtimes in order and moves to the first usable one

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** An agent is bound to one runtime. When that machine is offline or paused, its queued tasks wait until someone changes the runtime by hand.
- **Reproduce:** Bind an agent to a runtime, queue a task and take the runtime offline. At the pin nothing changes and nothing is recorded. `TestRuntimeFallbackLogOnlyPlan` fails without the sweep stage's planner.
- **Retire when:** Upstream moves an agent along an ordered list with settings per entry, and the same tests pass on it.
- **Rollback:** Revert the PR and run migration 990011 down, which drops the order, its settings and the move history. Every agent stays on the runtime it has at that moment.
