### fork-size-budget · Report net production lines

- **Status:** delivered
- **Verdict:** public
- **PR:** #281
- **Gap:** Upstream does not report this fork’s production delta.
- **Reproduce:** Open the Upstream conflicts workflow summary for a PR to see its production-line size, net fork total and change against main.
- **Scope:** The PR report measures from the PR merge base and keeps PR additions visible when upstream deletions reduce the net total. Each fork total is measured from its merge base with upstream. Local prepush reports the same counts when the upstream ref is available. The workflow also reports main’s size on Mondays at 02:00 UTC and on manual dispatch.
- **Retire when:** The fork has no production delta or upstream ships an equivalent report.
- **Rollback:** Revert the reporting change.
- **Upstream checked:** 9441cea4ae8d4ffa205d467376eefe07adc604e9 2026-12-30; nearest: none (searched: check-fork-size, fork-size); lacks: a report for this fork’s production delta.
