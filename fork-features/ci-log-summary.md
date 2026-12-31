### ci-log-summary · Summarize failing CI logs with redaction

- **Status:** delivered
- **Verdict:** public
- **PR:** #70
- **Gap:** CI logs can bury a failing assertion in a long stream and may contain sensitive values.
- **Reproduce:** Pipe a long failing log into `multica ci trim-log`. Check that the compact output keeps the failure and removes recognized secrets. See `server/internal/ciguard/trim_test.go`.
- **Retire when:** Upstream provides a bounded, redacted CLI summary of CI failures.
- **Rollback:** Revert the PR to remove the command.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: none (searched: ci trim-log, redacted CI log summary); lacks: the CI log summarizer command.
