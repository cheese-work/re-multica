### agent-review-activation-safety · Revoke stale review evidence and retry failed statuses

- **Status:** delivered
- **Verdict:** public
- **PR:** #261
- **Gap:** Native auto-merge can enforce required statuses and resolved conversations, but cannot derive model-lab provenance or invalidate a server-recorded PASS after unlinking. A path tier is advisory; `hold` blocks the status.
- **Reproduce:** Run the activation regression tests in `server/internal/handler/agent_review_test.go`: wrong-workspace installation binding, null labels on a second read, an unstarted author task and unlink followed by a status-write failure must never approve a PR.
- **PASS path:** `issue pull-requests record-pass` records the reviewer run's exact-head verdict. Named CLI/HTTP tests cover task-token forwarding; `TestAgentReviewCleanSessionUsesDaemonReceipt` rejects resumed or unproven sessions and accepts a fresh workflow run, independently of the enqueue compatibility flag.
- **Retire when:** Upstream supplies exact-head independent review statuses with durable revocation and bounded retries.
- **Rollback:** Keep `FF_AGENT_REVIEW_STATUS` off, revert this change, then run the down migration after removing any required status rule.
- **Upstream checked:** cb0260f685941dfa5aade2f653b6179b91c0cef9 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/9777; lacks: review provenance, hold enforcement and durable PASS revocation.
