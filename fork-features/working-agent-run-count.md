### working-agent-run-count · Show the total running work in the working-agents popup

- **Status:** delivered
- **Verdict:** public
- **PR:** #176
- **Gap:** The popup shows working agents and squads without the sum of their running work.
- **Reproduce:** Open the working-agents chip with multiple busy agents and squads. Check that its header sums the displayed running counts. See `workspace-agent-working-chip.test.tsx`.
- **Retire when:** Upstream shows the same total in issue and sub-issue working-agent popups.
- **Rollback:** Revert the PR. It changes display only.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/9162; lacks: an aggregate run count in the working-agents popup.
