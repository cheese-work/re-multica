### comment-code-verification · Track independent review of shell blocks in issue comments

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Issue comments can present executable shell blocks, but comment prose cannot establish that a fresh independent run reviewed the exact code.
- **Reproduce:** Enable `FF_COMMENT_CODE_VERIFICATION` in a disposable workspace. Post an agent-authored shell block with a `verify` fence marker or request a shell block by zero-based shell-block index at `POST /api/comments/{commentId}/code-block-verifications`. Read `code_block_verifications` with the comment. With a different-lab reviewer, a daemon with `code-verification-v1` can record a verdict from a fresh run. Editing the block or its execution metadata invalidates that record.
- **Retire when:** Upstream supports independently reviewed, exact-content verification of fenced shell blocks.
- **Rollback:** Turn the flag off and revert the feature. The verification table can remain.
- **Upstream checked:** 1aa1a63129240b32aa340ee6e5eee43488d08465 2026-12-30; nearest: none (searched: comment code verification, verify host, independent shell block); lacks: a server-owned per-block verification record and independent reviewer assignment.
