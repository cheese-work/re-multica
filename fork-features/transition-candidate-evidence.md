### transition-candidate-evidence · Require current pull-request evidence at configured issue transitions

- **Status:** delivered
- **Verdict:** public
- **PR:** #78
- **Gap:** An issue can advance after the linked PR head changes and its previous checks become stale.
- **Reproduce:** Enable `transition_evidence_gate`, link a PR whose green snapshot belongs to an older head, and attempt a preview or acceptance transition. See `TestTransitionGateRefusesStaleCandidateAtomically`.
- **Retire when:** Upstream checks current-head evidence consistently across issue status writers.
- **Rollback:** Disable `transition_evidence_gate` or revert the PR.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/12983; lacks: current-head check evidence at configurable decision and acceptance transitions.
