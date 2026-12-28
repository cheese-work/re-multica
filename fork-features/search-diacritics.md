### search-diacritics · Server search ignores diacritics and tolerates a small typo

- **Status:** delivered
- **Verdict:** public
- **PR:** #186
- **Gap:** Issue and project search compare lowercased text exactly, so Vietnamese typed without diacritics finds nothing, and neither does a query with one typo.
- **Reproduce:** Without this change, `TestSearchFoldsVietnameseDiacritics` and `TestSearchToleratesOneTypo` in `server/internal/handler` fail.
- **Scope:** Server search used by the API and CLI. Matches in the query's own spelling rank first. The typo fallback runs only when the first page is empty and gives up after one second. The web local search index is covered by `search-diacritics-web`.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: none (searched: diacritic, unaccent, accent search, vietnamese search, typo tolerance, fuzzy issue search, levenshtein, similarity); lacks: diacritic folding and typo tolerance in server search
- **Retire when:** Upstream search folds diacritics and tolerates typos.
- **Rollback:** Revert the PR. The `unaccent` extension can stay installed, or be removed with the down migration.
