### agent-only-thread-folding · Fold agent-only issue threads by default when several threads exist

- **Status:** delivered
- **Verdict:** public
- **PR:** #339
- **Gap:** Agent-only threads can crowd out threads where a person is involved.
- **Reproduce:** Open an issue with a human thread and a separate agent-only thread. Check that only the latter starts folded and that reopening it persists across reload. See `agent-handoff-fold.test.ts` and `comment-collapse-store.test.ts`.
- **Retire when:** Upstream applies equivalent thread defaults, explicit reader overrides and target navigation.
- **Rollback:** Revert the PR to restore previous fold defaults.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/13154; lacks: whole-thread defaults based on human involvement; its handoff folding addresses intermediate comments.
