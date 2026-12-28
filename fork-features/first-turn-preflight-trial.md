### first-turn-preflight-trial · Measure access preflight observations on first issue turns

- **Status:** delivered
- **Verdict:** public
- **PR:** #285
- **Gap:** A standalone preflight report cannot measure access observations at the time a run actually begins.
- **Reproduce:** Enable the short trial on a test project and launch a new issue. Check for one observation before its first provider turn and verify a retry does not replace it. See `preflight_trial_test.go` and `scripts/preflight-trial.test.py`.
- **Retire when:** Upstream records equivalent trial observations, or the experiment is removed after its evaluation.
- **Rollback:** Unset `MULTICA_PREFLIGHT_SCRIPT` or revert the PR. Existing observations remain available for the audit.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: none (searched: preflight trial, preflight_trial_v1, first turn access checks); lacks: a bounded, report-only trial called before an issue’s first provider turn.
