### merged-pr-efficiency · Show cost and runs per merged pull request in Analytics

- **Status:** delivered
- **Verdict:** public
- **PR:** #50
- **Gap:** Usage totals do not show how many merged pull requests those runs delivered.
- **Reproduce:** Open Analytics → Usage for a period with agent runs on linked, merged pull requests. Check the two per-PR ratios and their empty state when the merge count is zero. See `TestDashboardDeliveryDailyCountsAgentMergedPRs`.
- **Retire when:** Upstream shows the same scoped ratios with deduplicated merges and the same time and project filters.
- **Rollback:** Revert the PR. The endpoint and tiles use existing records.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: none (searched: cost per merged PR, runs per merged PR, dashboard/delivery/daily); lacks: a scoped daily count of merged PRs for Analytics ratios.
