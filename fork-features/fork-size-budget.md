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

#### RC-1158 cumulative grant

Approval `01a2c5e6-8126-7305-a623-d7f5f1575f09` covers steps 2–4 of RC-1158
into `main` in this repository. It applies to the child issues for all three
steps, including RC-1199 for step 3. The shared allowance is 700 net
production lines. Each PR may change up to 300 production lines, counting
additions plus deletions. Any smaller step-specific cap still applies.

For each implementation PR, add one immutable
`fork-features/size-exemptions/rc-1158-pr-<number>.json` with `approval`, `pr`,
`issue` (the child issue key), `step` (2, 3, or 4), and `netLines`. Measure
`netLines` as production additions minus deletions since the PR merge base,
using the production path filter in `scripts/check-fork-size.mjs`.
Charge the positive part of that number to the allowance. Count each PR's
first receipt in main's history once. Reverts do not restore allowance.

The PR updates the shared marker to its own PR number and states the
cumulative spend after that PR. Concurrent claims update the same line and
must reconcile against current `main`. Independent review verifies the
child issue, step, measured lines, receipt, and cumulative total before merge.
The prerequisite consumes zero lines. Set the marker to `closed` when
steps 2–4 are complete. The fork-size workflow remains reporting-only.

- **Last RC-1158 grant PR:** #655 (252 of 700 net production lines used)

#### RC-1214 one-time grant

Approval `01a2c5e6-6399-70f7-83d5-6dff15416604` covers only PR #529 into
`cheese-work/re-multica:main` for comment, attachment and run reference chips.
It allows up to 300 net production lines. This policy change uses zero lines.

PR #529 adds one immutable `fork-features/size-exemptions/rc-1214-pr-529.json`
with that `approval`, `pr` (529), `issue` (RC-1214), `netLines` and `repayment`.
Measure production additions minus deletions from the PR merge base using
the path filter in `scripts/check-fork-size.mjs`. Independent review verifies
the scope, receipt and limit. Repay through upstream adoption or equivalent
production deletions. Unused lines expire on merge. A revert does not renew
the grant. The fork-size workflow remains reporting-only.

#### RC-1153 cumulative grant

Approval `01a2d4d7-d869-759a-b17d-4d550de2e9f3` raises the RC-1153
allowance from 480 to 530 net production lines. PR #734 brought cumulative
spend to 401 lines. The run dialog may use the remaining 129 lines, measured
with the production path filter in `scripts/check-fork-size.mjs`.
Independent review verifies the measured delta and cumulative spend.
