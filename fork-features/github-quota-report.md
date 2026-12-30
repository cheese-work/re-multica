### github-quota-report · Inspect GitHub App quota and API callers

- **Status:** delivered
- **Verdict:** public
- **PR:** #390
- **Gap:** The GitHub snapshot client has no workspace-scoped report for installation quota and REST caller counts.
- **Reproduce:** Run `multica github rate-limit` for a workspace with a GitHub App installation. The command is absent upstream.
- **Scope:** `GET /api/github/rate-limit`, snapshot REST caller counters, and CLI table and JSON output.
- **Retire when:** Upstream provides the equivalent quota and caller report.
- **Rollback:** Revert #390 to remove the quota endpoint, counters, and CLI command.
- **Upstream checked:** 80fc5951f48ab9d6cc1977d54464a31f10241b81 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/13227; lacks: a workspace quota report and caller counts.
