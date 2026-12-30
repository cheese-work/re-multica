### github-quota-report · Inspect GitHub App quota and API callers

- **Status:** delivered
- **Verdict:** public
- **PR:** #390
- **Gap:** The GitHub snapshot client has no workspace-scoped report for installation quota and API caller counts.
- **Reproduce:** Run `multica github rate-limit` for a workspace with a GitHub App installation. The command is absent upstream.
- **Scope:** `GET /api/github/rate-limit`, REST and GraphQL quota windows, snapshot and managed GitHub caller counters, and CLI table and JSON output.
- **Retire when:** Upstream provides the equivalent quota and caller report.
- **Rollback:** Set `GITHUB_API_HEADROOM_FLOOR=0` on the server to allow reads at any quota level. Revert #390 and subsequent quota changes to remove the report.
- **Upstream checked:** 80fc5951f48ab9d6cc1977d54464a31f10241b81 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/13227; lacks: a workspace quota report and caller counts.
