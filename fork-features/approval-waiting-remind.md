### approval-waiting-remind · Show who can approve and send an issue reminder

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** A member who files a configuration approval needs to see who can approve it and remind that owner without exposing the proposed values.
- **Reproduce:** Open a source issue as a signed-in non-owner. Send a reminder and retry within 24 hours. The owner gets one Inbox notice that opens the source comment.
- **Retire when:** Upstream shows a value-free waiting state and supports an issue-linked, rate-limited owner reminder.
- **Rollback:** Revert #826. The existing approval flow and stored proposals continue to work with the nullable cooldown column.
- **Upstream checked:** 88c2c27dfcafa429ed3a039a801a4921a18b630f 2026-12-31; nearest: https://github.com/multica-ai/multica/pull/14318; lacks: a waiting card and issue-linked reminder for task-bound configuration approvals.
