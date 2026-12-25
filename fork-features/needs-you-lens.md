### needs-you-lens · See every open gate on your work in one Inbox lens

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** the Inbox is notification-backed, so archiving a row hides an unanswered question or a review that is waiting on a person, and nothing shows that a review PASS is for an older head
- **Reproduce:** have an agent ask a question on your issue, archive the notification, and look for the open question in the Inbox
- **Retire when:** upstream ships a server-derived view of open obligations that survives archive and shows the reviewed revision
- **Rollback:** revert the PR, then drop `idx_comment_open_question` (migration 990016 down)
