### burn-governor · Record quota-window pace decisions without enforcing them

- **Status:** delivered
- **Verdict:** public
- **PR:** #221
- **Gap:** Upstream fixed run caps do not record quota-window consumption pace.
- **Reproduce:** Run TestBurnGovernorIncompleteWindowNeverLowers and TestBurnGovernorOnlyRecords in server/internal/service/burn_governor_test.go.
- **Scope:** server/internal/service/burn_governor.go, its scheduler registration and burn_decision queries/table record every 15 minutes. Pace is used percentage divided by elapsed percentage; incomplete snapshots never relax a hold. PR #318 excludes traffic-unavailable accounts from missing-reading holds. Decisions are log-only: run admission does not enforce them; 30 days of decisions are retained.
- **Retire when:** Upstream records equivalent bounded quota-window pace decisions with safe incomplete-reading behavior.
- **Rollback:** Remove the scheduled registration or revert the implementation; preserve deployed migrations.
- **Upstream checked:** 568ef1a0b7d0eee26f6221e893c09ad3d9004760 2026-12-27; nearest: none (searched: burn governor, quota pace); lacks: Upstream fixed run caps do not record quota-window consumption pace.
