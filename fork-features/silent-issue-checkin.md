### silent-issue-checkin · Let an issue run finish quietly when it has nothing to report

- **Status:** delivered
- **Verdict:** public
- **PR:** #183
- **Gap:** An automatic issue run can produce a fallback comment even when it found nothing new.
- **Reproduce:** From an automatic issue run, call `multica issue wakeup checkin <issue-id> --note "No change"` and finish. Verify that no fallback comment appears. The same check-in must be refused for a run answering a member comment.
- **Retire when:** Upstream supports silent issue check-ins for the same triggers and preserves replies to member comments.
- **Rollback:** Revert the PR. Runs without a posted comment resume the prior fallback behavior.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/13282; lacks: a merged check-in path that also works without a wakeup and protects member replies.
