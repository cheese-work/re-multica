### search-diacritics-web · Web search ignores diacritics

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** The web client searches its local index by lowercased text, so Vietnamese typed without diacritics finds nothing.
- **Reproduce:** Without this change, the `diacritics` tests in `packages/core/search-index/engine.test.ts` fail.
- **Scope:** Matching, ranking, snippets and highlighting of the web local search index, following server search. No typo fallback.
- **Retire when:** Upstream local search folds diacritics.
- **Rollback:** Revert the PR.
