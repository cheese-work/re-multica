### gh-proxy-graphql-repo · Use the App token for GraphQL calls that name one repository

- **Status:** delivered
- **Verdict:** public
- **PR:** #224
- **Gap:** The task `gh` proxy picks a repository from `-R`, REST paths, `GH_REPO` and the working directory, never from a GraphQL query. A `gh api graphql` call run outside a checkout falls back to the machine's own `gh` login, and fails where there is none.
- **Reproduce:** In a bot-identity task, outside any checkout and without a local `gh` login, `gh api graphql` with `repository(owner:, name:)` for a connected repository asks for `gh auth login`.
- **Retire when:** Upstream resolves the repository from the query, and the same tests pass against it.
- **Rollback:** Revert the PR. No schema change.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: gh-proxy graphql); lacks: reading the repository from a GraphQL query
