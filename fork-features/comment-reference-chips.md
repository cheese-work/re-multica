### comment-reference-chips · Open issue comments, files and runs by short reference

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** A short comment ID, run ID or file digest in a comment needs a manual lookup.
- **Reproduce:** Create two comments on an issue. Cite a unique hex prefix of the first comment ID in the second, then open the issue in the web client. The prefix should jump to the first comment.
- **Scope:** Resolve unique references among visible objects of the same issue. Store the SHA-256 of a new file upload in a nullable attachment column. Show chips on desktop and mobile web. Open the newest match for identical file digests. Keep existing links, URLs and fences.
- **Retire when:** Upstream links unique issue-local references in comments and recognizes uploaded file digests.
- **Rollback:** Revert the PR. The optional attachment column can remain.
- **Upstream checked:** f1decae6d078061f91ef6b96245836139eb16ff7 2026-12-29; nearest: https://github.com/multica-ai/multica/issues/4701; lacks: clickable issue-local comment, attachment and run references in the web UI
