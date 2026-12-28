### open-only-issue-list · Keep answering `open_only=true` on the issue list

- **Status:** delivered
- **Verdict:** public
- **PR:** #129
- **Gap:** Since v0.17.3 (MUL-12032) upstream answers `GET /api/issues?open_only=true` and the same key on `POST /api/issues/query` with 400, so scripts and API integrations that send it stop working when the server upgrades.
- **Reproduce:** At v0.17.3, `server/internal/handler/issue_open_only_test.go` fails: every `open_only=true` request returns 400.
- **Scope:** The old contract: all open issues in one response without paging, combined only with the filters it always honoured. It runs on the paginated list query, so upstream's removed `ListOpenIssues` SQL stays removed. No web, desktop, CLI or MCP client in this repository sends the parameter.
- **Retire when:** Upstream accepts the parameter again, or the fork announces its removal with a transition period.
- **Rollback:** Delete `issue_open_only.go` and its test, and restore upstream's `ListIssues`; callers then get 400.
