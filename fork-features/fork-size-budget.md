### fork-size-budget · Bound net production growth per pull request

- **Status:** delivered
- **Verdict:** public
- **PR:** #281
- **Gap:** Upstream has an image budget but no production-line budget for this fork.
- **Reproduce:** A PR adding 301 production lines passes the upstream conflict check without an exemption.
- **Scope:** `scripts/check-fork-size.mjs`, its Git-history tests and `.github/workflows/upstream-conflicts.yml`. Net production lines relative to upstream; fail above 300 unless the PR body supplies a reason for independent review. Print PR size, fork total and change against main. Missing refs and uncountable production content fail closed. Legacy heads use main's script and ceiling. Compare main's total plus the PR delta, so a stale branch does not restore already removed lines in the count. An unchanged stale constant uses main's ceiling; an edited constant cannot rise against its merge-base or main. The total ceiling starts at 32,640 (main at b9ba962f7) and cannot rise. A PR below it must lower the constant to its reached total. A net addition above it requires the existing exemption line naming what leaves the fork in return, or stating the owner ordered the feature. Independent review assesses that reason. Deletions and zero-growth PRs can recover an exempted total above the ceiling without another exemption; a reduction below the ceiling still lowers the constant. Current ceiling: 32,141 after removal of the unused reservation pipeline (#314), including the concurrent main change #318.
- **Retire when:** The fork has no production delta or upstream ships an equivalent size budget.
- **Rollback:** Revert this change to remove the size step, script, tests and entry.
- **Upstream checked:** cb0260f685941dfa5aade2f653b6179b91c0cef9 2026-12-27; nearest: none (searched: check-fork-size, fork size budget); lacks: a net production-line PR budget.
