### question-card-browser-push · Open the exact request card from Web Push

- **Status:** delivered
- **Verdict:** public
- **PR:** #543
- **Gap:** Upstream Web Push also alerts on chat and other Inbox activity. An issue-level link can miss the pending question or approval, and a replay can send another alert.
- **Reproduce:** Register an eligible browser, create a question or an app approval alongside routine activity, and replay the card event. Only the new card should alert once per device, and tapping the alert should open that card.
- **Scope:** Browser push delivery, per-card delivery receipts, and service worker notification handling.
- **Retire when:** Upstream can notify only for new questions and approvals, deduplicates per card and endpoint, and opens the exact card on tap.
- **Rollback:** Revert #543. The server no longer uses the receipt table after the revert.
- **Upstream checked:** c35a4a6750fc59d312d3f819406b8a959f360f4a 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/14034; lacks: request-only delivery, per-device card deduplication, and exact-card targets
