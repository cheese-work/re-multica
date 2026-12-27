### open-pr-overlap-warning · Warn when an open pull request already changes the files about to be edited

- **Status:** delivered
- **Verdict:** public
- **PR:** #367
- **Gap:** Upstream gives an agent no way to learn that another open pull request changes the same files until the merge conflicts.
- **Reproduce:** At the pin `scripts/check-open-pr-overlap.mjs` does not exist, and two open pull requests can edit one file without either author being told.
- **Scope:** `scripts/check-open-pr-overlap.mjs` and one bullet in `AGENTS.md`. Read-only, warning only, never blocking.
- **Retire when:** Upstream warns about file overlap between open pull requests.
- **Rollback:** Delete the script, its test and the `AGENTS.md` bullet.
- **Upstream checked:** 0ab6397e7bcb02bd20421d05b39d40a2ce02a88d 2026-12-28; nearest: none (searched: overlap, open pull request, same files); lacks: any check between open pull requests
