### plugin-repository-token · An installed plugin can read GitHub without a personal token

- **Status:** delivered
- **Verdict:** public
- **PR:** #226
- **Gap:** A plugin server has no way to reach the repositories the workspace already linked through the GitHub App. It has to store a personal access token, or a copy of the App private key.
- **Reproduce:** A manifest with the scope `repositories:read` is rejected, and `POST /v1/github/repository-token` answers 404.
- **Scope:** The `repositories:read` scope, `POST /v1/github/repository-token` (installation token only; contents, pull requests and metadata read; audited) and its label on the install screen.
- **Retire when:** Upstream gives plugins a GitHub scope with a read-only token.
- **Rollback:** Revert the PR. Tokens already issued expire within an hour. No migration.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: "repositories:", "repository-token" and scope constants in the source at that SHA; upstream issues and PRs not searched); lacks: any GitHub scope for plugins
