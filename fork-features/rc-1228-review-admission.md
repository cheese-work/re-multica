### rc-1228-review-admission · Admit agent reviews after required CI

- **Status:** delivered
- **Verdict:** public
- **PR:** #597
- **Gap:** The GitHub CI handoff checks CI when it selects a reviewer. Other triggers can reach the reviewer through the daemon claim path.
- **Reproduce:** Link an open GitHub PR, leave a required check red or missing, and move the issue to Agent Review. Replay the workflow, agent mention, wakeup, and rerun paths in `server/internal/handler/pr_ci_handoff_test.go`.
- **Retire when:** Upstream applies one exact-head check gate across automatic review triggers and returns stalled assignments to the author.
- **Rollback:** Revert the server PR to restore the preceding CI handoff behavior.
- **Upstream checked:** 4be41e52a018792c7c4ecd284596840ee4101ca8 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/12660; lacks: GitHub CI admission across status transitions, mentions, wakeups, and reruns.
