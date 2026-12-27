### search-diacritics-web · Web search ignores diacritics

- **Status:** delivered
- **Verdict:** public
- **PR:** #210
- **Gap:** The web client searches its local index by lowercased text, so Vietnamese typed without diacritics finds nothing.
- **Reproduce:** Without this change, the `diacritics` tests in `packages/core/search-index/engine.test.ts` fail.
- **Scope:** Matching, ranking, snippets and highlighting of the web local search index, following server search. No typo fallback.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: none (searched: diacritic, diacritics, unaccent, accent search, vietnamese search, NFD); lacks: any diacritic folding in local search
- **Retire when:** Upstream local search folds diacritics.
- **Rollback:** Revert the PR.
