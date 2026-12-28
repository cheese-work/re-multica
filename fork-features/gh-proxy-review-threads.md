### gh-proxy-review-threads · Resolve review threads with scoped App credentials

- **Status:** delivered
- **Verdict:** public
- **PR:** #240
- **Gap:** ID-only review thread mutations cannot select an App credential outside a repository checkout.
- **Reproduce:** Run `gh api graphql` with an ID-only `resolveReviewThread` outside a checkout in a managed run; no repository token is selected.
- **Retire when:** Upstream resolves review thread node ownership with existing single-repository run credentials before selecting the mutation token.
- **Rollback:** Revert the thread lookup and invocation classification additions; ID-only mutations resume their existing credential path.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: resolveReviewThread, GraphQL token, gh-auth in main, open PRs and issues); lacks: thread node ownership lookup for credential selection. Public search found no equivalent; authenticated upstream PR/issue search was unavailable.
