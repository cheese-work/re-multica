### comment-origin · Show whether a person's comment was written in the app or with a token

- **Status:** delivered
- **Verdict:** public
- **PR:** #152
- **Gap:** A comment posted with a person's access token (CLI, API script, agent holding the token) reads like one they typed. Upstream records only external MCP writes in `comment.actor_source`.
- **Reproduce:** At the pin, `server/internal/handler/comment_origin_test.go` fails: a token comment and a session comment both have no `actor_source`.
- **Scope:** `comment_origin.go`, `credential_session.go`, `cmd_issue_comment_origin.go`, `comment-origin-badge.tsx`, one call at each member comment write (a message to a running turn and the drain message included), two columns in `UpdateComment` (and `BumpCommentRevision`, for an edit of the attachments alone), the `comment.origin` strings. No migration.
- **Retire when:** Upstream marks a comment's credential in the API and the timeline.
- **Rollback:** Revert the commit; stored `session` and `token` values are ignored by every reader.
