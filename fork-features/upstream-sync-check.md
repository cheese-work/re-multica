### upstream-sync-check · List upstream changes that can silently break a fork feature

- **Status:** delivered
- **Verdict:** public
- **PR:** #113
- **Gap:** Upstream has no fork to protect. A merge without a conflict can add upstream code that skips a fork rule, and tests stay green.
- **Reproduce:** At the pin the script does not exist, and `scripts/check-upstream-sync.test.mjs` fails.
- **Scope:** `scripts/check-upstream-sync.mjs` and `.github/workflows/upstream-sync-check.yml`. Read-only, at most 20 items, never blocking.
- **Retire when:** The fork has no delta, or stops merging upstream.
- **Rollback:** Delete the script, its test, the workflow and the "Upstream Sync" part of `CONTRIBUTING.md`.
