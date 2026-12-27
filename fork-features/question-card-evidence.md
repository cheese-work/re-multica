### question-card-evidence · Check evidence before question cards park issues

- **Status:** delivered
- **Verdict:** public
- **PR:** #264
- **Gap:** Question-card parking bypasses the shared transition evidence check.
- **Reproduce:** Enable transition_evidence_gate and ask a question without decision_kind on an in-progress issue.
- **Scope:** API payload and CLI --decision-kind; atomic refusal before parking; reopened cards remain usable when proof expires. Default off, no UI change.
- **Retire when:** Upstream applies its transition evidence check to question cards.
- **Rollback:** Disable transition_evidence_gate or revert.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: transition_evidence_gate, decision_kind); lacks: evidence-checked question-card parking
