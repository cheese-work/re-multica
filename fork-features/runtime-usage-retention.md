### runtime-usage-retention · Keep rolled-up usage when a runtime is removed

- **Status:** delivered
- **Verdict:** public
- **PR:** #255
- **Gap:** Detaching task history dirties the old runtime bucket although no replacement bucket exists.
- **Reproduce:** Record usage, roll it up, delete its runtime, and run the rollup again; existing hourly totals disappear.
- **Retire when:** Upstream preserves historical rollups on runtime detach.
- **Rollback:** The follow-up down migration restores the previous rollup functions and removes the attribution trigger, retaining attribution data for reapplication.
- **Upstream checked:** cb0260f685941dfa5aade2f653b6179b91c0cef9 2026-12-27; nearest: none (searched: runtime deleting usage; rollup delete, open PRs and issues); lacks: detach preservation in hourly invalidation trigger (legacy daily pipeline was dropped in migration 103).

- **Pending usage:** Retain detached task attribution so new usage and queued corrections remain discoverable (RC-741 follow-up).

- **Correction:** Retained attribution also follows issue project changes; both migration directions preserve migration 957 queue fairness.
