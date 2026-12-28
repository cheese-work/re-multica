### blocked-typed-wait · Require a tracked dependency for agent moves to blocked

- **Status:** delivered
- **Verdict:** public
- **PR:** #64
- **Gap:** An agent can park an issue in blocked with only a prose explanation.
- **Reproduce:** Move an issue to blocked from an agent run without a blocker, condition wakeup or open question. Expect `blocked_without_typed_wait` and an unchanged status. See `TestAgentMoveToBlockedNeedsTypedWait`.
- **Retire when:** Upstream enforces the same tracked-dependency requirement for agent moves.
- **Rollback:** Revert the PR. Existing issues and wait records are preserved.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/issues/12384; lacks: a typed wait requirement at the status transition.
