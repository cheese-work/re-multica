### gh-proxy-review-threads · Resolve review threads with scoped App credentials

- **Status:** delivered
- **Verdict:** public
- **PR:** #240
- **Gap:** ID-only review thread mutations cannot select an App credential outside a repository checkout.
- **Reproduce:** Run `gh api graphql` with an ID-only `resolveReviewThread` outside a checkout in a managed run; no repository token is selected.
- **Discovery:** Only repositories named in the run claim are checked. The daemon logs sanitized lookup outcomes when it cannot identify a repository.
- **Retire when:** Upstream resolves review thread node ownership with existing single-repository run credentials before selecting the mutation token.
- **Rollback:** Revert the thread lookup and invocation classification additions; ID-only mutations resume their existing credential path.
- **Upstream checked:** 88c2c27dfcafa429ed3a039a801a4921a18b630f 2027-01-01; nearest: https://github.com/multica-ai/multica/issues/10105; lacks: ID-only review-thread repository discovery. Checked upstream server source and public PR and issue search for resolveReviewThread and managed App credentials.
