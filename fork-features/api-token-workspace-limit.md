### api-token-workspace-limit · Limit existing API tokens to one workspace

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Settings cannot change the workspace scope of an existing API token.
- **Reproduce:** Open Settings → Developer access → API tokens and inspect an account-wide token.
- **Scope:** Limit one or all tokens to the current workspace and undo that limit on the same screen.
- **Retire when:** Upstream offers an equivalent workspace limit and undo for existing API tokens.
- **Rollback:** Undo the limit from Settings before reverting the PR.
- **Upstream checked:** 3009ae3b98dad7ff03bd28091f0e7b80029b1476 2026-12-30; nearest: https://github.com/multica-ai/multica/blob/main/apps/docs/content/docs/auth-tokens.mdx; lacks: changing an existing API token's workspace scope
