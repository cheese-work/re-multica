### fork-size-budget · Bound net production growth per pull request

- **Status:** delivered
- **Verdict:** public
- **PR:** #281
- **Gap:** Upstream has an image budget but no production-line budget for this fork.
- **Reproduce:** A PR adding 301 production lines passes the upstream conflict check without an exemption.
- **Scope:** `scripts/check-fork-size.mjs`, its Git-history tests and `.github/workflows/upstream-conflicts.yml`. Net production lines relative to upstream; fail above 300 unless the PR body supplies a reason for independent review. Print PR size, fork total and change against main. Missing refs and uncountable production content fail closed. No total ceiling.
- **Retire when:** The fork has no production delta or upstream ships an equivalent size budget.
- **Rollback:** Revert this change to remove the size step, script, tests and entry.
- **Upstream checked:** cb0260f685941dfa5aade2f653b6179b91c0cef9 2026-12-27; nearest: none (searched: check-fork-size, fork size budget); lacks: a net production-line PR budget.
