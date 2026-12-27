### doc-freshness · Flag documentation after its source changes

- **Status:** delivered
- **Verdict:** public
- **PR:** #360
- **Gap:** Project source references have no history-based freshness check.
- **Reproduce:** Change a listed source file after the document's recorded commit.
- **Retire when:** Upstream supplies a source-history checker for documents.
- **Rollback:** Remove scripts/doc-freshness.mjs and its test; no stored data changes.
- **Upstream checked:** 0ab6397e7bcb02bd20421d05b39d40a2ce02a88d 2026-12-28; nearest: none (searched: doc freshness); lacks: a source-history checker in scripts/.
