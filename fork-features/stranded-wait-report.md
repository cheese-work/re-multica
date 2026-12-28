### stranded-wait-report · List issues in wait statuses that have nothing to wake them

- **Status:** delivered
- **Verdict:** public
- **PR:** #76
- **Gap:** A wait status can outlive its dependencies without a read-only report showing the stranded issue.
- **Reproduce:** Run `multica issue stranded --idle 6h` with an unchanged wait-status issue that has no live wait or pending run. Add a live condition wakeup and confirm it disappears. See `TestListStrandedWaitIssues`.
- **Retire when:** Upstream provides a scoped report with the same wait and pending-run semantics.
- **Rollback:** Revert the PR and stop calling the report.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/13937; lacks: a report for parked issues whose native waits are spent.
