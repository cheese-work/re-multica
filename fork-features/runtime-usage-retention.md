### runtime-usage-retention · Keep rolled-up usage when a runtime is removed

- **Status:** delivered
- **Verdict:** public
- **PR:** #255
- **Gap:** Detaching task history dirties the old runtime bucket although no replacement bucket exists.
- **Reproduce:** Record usage, roll it up, delete its runtime, and run the rollup again; existing hourly totals disappear.
- **Retire when:** Upstream preserves historical rollups on runtime detach.
- **Rollback:** Apply the paired down migration; it restores invalidation on detach.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: runtime deleting usage; rollup delete, open PRs and issues); lacks: detach preservation in hourly invalidation trigger (legacy daily pipeline was dropped in migration 103).
