### preview-proof-transition · Require current preview proof at preview decisions

- **Status:** delivered
- **Verdict:** public
- **PR:** #257
- **Related PRs:** #246, #247. Preview evidence API, storage and CLI used by the transition gate.
- **Gap:** Preview records do not yet participate in the shared transition evidence check.
- **Reproduce:** Enable the transition evidence gate, link an open PR with current passing checks, and request a preview decision without a preview record.
- **Scope:** Every open GitHub or self-hosted PR needs a current-head record with all steps passed, an agent writer different from the mover, and a surviving issue video. Default off; no UI change.
- **Retire when:** Upstream enforces equivalent revision-bound preview records.
- **Rollback:** Disable the transition evidence gate or revert this change.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: transition_evidence_gate, preview proof); lacks: shared transition enforcement of current-head preview records
