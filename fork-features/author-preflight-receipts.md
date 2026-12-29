### author-preflight-receipts · Check PR receipts before pushing

- **Status:** delivered
- **Verdict:** public
- **PR:** #535
- **Gap:** The database-free author preflight could skip the fork-size check when the upstream ref was absent, and the fork ledger check could skip coverage from the planned PR description.
- **Reproduce:** Use a feature title and a PR description containing a valid `Fork-Feature:` line but no `Upstream checked:` receipt. Run `PR_TITLE='feat: example' PR_BODY="$(cat pr-body.md)" make prepush`. The fork ledger check prints the line to add.
- **Scope:** The author preflight fetches the upstream ref if it is missing for a production change, checks planned PR metadata from `PR_TITLE` and `PR_BODY`, and prints the expected fork-size debt receipt when it is missing or wrong.
- **Retire when:** Upstream preflight verifies equivalent PR metadata and receipts at the author boundary.
- **Rollback:** Revert PR #535.
- **Upstream checked:** 4add81837cf815598d06b0a1359f083b91b6edac 2026-12-30; nearest: none (searched: prepush, pre-push); lacks: local fork-size and fork-feature receipt checks for a planned PR.
