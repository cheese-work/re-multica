### repository-approval-card · Approve repository additions inline

- **Status:** delivered
- **Verdict:** public
- **PR:** #697
- **Gap:** Owners can add repositories in Settings, but agents cannot present a proposed addition for passkey approval in the issue.
- **Reproduce:** File a repository addition from an agent run. The owner needs the proposed URL and sparse paths, an approve or decline action, and a receipt on the source issue.
- **Retire when:** Upstream offers owner-only passkey approval and a receipt for a task-bound repository addition.
- **Rollback:** Revert #697 to remove the inline renderer, locator and notification. The existing approval API and stored registry entries remain available.
- **Upstream checked:** c9f114ce1b82b87cd49e019861721d117f12c539 2026-12-31; nearest: https://github.com/multica-ai/multica/pull/14318; lacks: task-bound repository proposals and an inline owner approval for repository additions.
