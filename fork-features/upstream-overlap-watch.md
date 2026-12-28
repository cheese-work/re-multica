### upstream-overlap-watch · Warn when upstream ships what the fork is still building

- **Status:** delivered
- **Verdict:** public
- **PR:** #201
- **Gap:** Nothing compares upstream with fork work that is not merged yet, so the fork built an Inbox tab that upstream had already shipped.
- **Reproduce:** At the pin, `scripts/check-upstream-overlap.test.mjs` does not exist and an entry without `Upstream checked` passes.
- **Scope:** `scripts/check-upstream-overlap.mjs`, the `Upstream checked` rule in `scripts/check-fork-features.mjs` and one step in `.github/workflows/upstream-conflicts.yml`.
- **Retire when:** The fork has no delta, or stops building its own features.
- **Rollback:** Revert the PR and pause the daily job that runs the script.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: none (searched: fork ledger, upstream overlap, check-upstream); lacks: any fork to compare with
