### cli-raw-api · Call an authenticated application API route from the CLI

- **Status:** delivered
- **Verdict:** public
- **PR:** #268
- **Gap:** A route without a named CLI command needs a separate HTTP client and authentication setup.
- **Reproduce:** Run `multica api GET /api/workspaces` against the configured server and verify that failures return a nonzero exit. See `cmd_api_test.go` for task-token and redirect controls.
- **Retire when:** Upstream ships an equivalent scoped raw command and its authentication and safety controls cover these cases.
- **Rollback:** Revert the PR to remove the raw command.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/13990; lacks: a merged authenticated raw API command with equivalent task-run controls.
