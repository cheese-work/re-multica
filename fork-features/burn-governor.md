### burn-governor · Record quota-window pace decisions without enforcing them

- **Status:** delivered
- **Verdict:** public
- **PR:** #221
- **Gap:** Upstream fixed run caps do not record quota-window consumption pace.
- **Reproduce:** Run `go test ./internal/service -run TestBurnGovernor` from `server` with a migrated disposable database.
- **Scope:** server/internal/service/burn_governor.go, its scheduler registration and burn_decision queries/table record every 15 minutes. Pace is used percentage divided by elapsed percentage; incomplete snapshots never relax a hold. PR #318 excludes traffic-unavailable accounts from missing-reading holds. Pace decisions are log-only and retained for 30 days. Per-provider saver predictions use fresh quota remaining and two distinct readings to enter or recover. The default-off workspace switch `provider_saver_auto` lets the recorded saver decision use provider admission and fallback, with a 24-hour cap and precedence for human policy. Use `scripts/metrics/provider_saver_report.sql` with a read-only PostgreSQL connection to compare predictions with recorded provider quota failures.
- **Retire when:** Upstream records equivalent bounded quota-window pace decisions with safe incomplete-reading behavior.
- **Rollback:** Disable `provider_saver_auto` to restore log-only quota behavior. To remove the meter, revert the scheduler registration and preserve deployed migrations.
- **Upstream checked:** 17d5a6c3ee0fe2e94914dfb82c2e335e510fedcc 2027-01-02; nearest: https://github.com/multica-ai/multica/pull/8931; lacks: Meter-driven per-provider saver with priority admission and approved fallback routes.
