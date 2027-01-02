### burn-governor · Record quota-window pace decisions without enforcing them

- **Status:** delivered
- **Verdict:** public
- **PR:** #221
- **Gap:** Upstream fixed run caps do not record quota-window consumption pace.
- **Reproduce:** Run `go test ./internal/service -run TestBurnGovernor` from `server` with a migrated disposable database.
- **Scope:** server/internal/service/burn_governor.go, its scheduler registration and burn_decision queries/table record every 15 minutes. Pace is used percentage divided by elapsed percentage; incomplete snapshots never relax a hold. PR #318 excludes traffic-unavailable accounts from missing-reading holds. Decisions are log-only: run admission does not enforce them; 30 days of decisions are retained. Per-provider saver predictions use fresh quota remaining and two distinct readings to enter or recover. Use `scripts/metrics/provider_saver_report.sql` with a read-only PostgreSQL connection to compare predictions with recorded provider quota failures.
- **Retire when:** Upstream records equivalent bounded quota-window pace decisions with safe incomplete-reading behavior.
- **Rollback:** Remove the scheduled registration or revert the implementation; preserve deployed migrations.
- **Upstream checked:** bf3e2d73c27cb4c2454e52c4d43ff16f57955cd9 2027-01-02; nearest: none (searched: burn governor, Sub2API quota); lacks: Stored per-provider quota readings and saver predictions.
