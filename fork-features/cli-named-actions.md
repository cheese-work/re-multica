### cli-named-actions · Expose existing resource actions as named CLI commands

- **Status:** delivered
- **Verdict:** public
- **PR:** #294
- **Related PRs:** #295 extends the command coverage.
- **Gap:** Several existing API actions have no named CLI command for terminal users.
- **Reproduce:** Run `multica runtime rate-limits --help` and `multica issue environment --help`. Replay the mock-server tests in `cmd_named_actions_test.go` and `cmd_named_actions_more_test.go`.
- **Retire when:** Upstream CLI covers the same runtime, agent, autopilot, issue, workspace, doc and skill actions.
- **Rollback:** Revert the two PRs. The server routes and permission rules stay in place.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/11326; lacks: equivalent named CLI commands across the listed resources.
