### agent-handoff-notification · Mute routine agent reassignment notifications

- **Status:** delivered
- **Verdict:** public
- **PR:** #528
- **Gap:** Muting assignment notifications also silences personal assignments. Agent handoffs are part of that group.
- **Reproduce:** Subscribe to an issue and have an agent reassign it to another agent. The reassignment arrives under Assignments.
- **Retire when:** Upstream offers a preference for agent-to-agent or agent-to-squad assignments that preserves personal assignments.
- **Rollback:** Revert this change. The stored preference key becomes unused.
- **Upstream checked:** f1decae6d078061f91ef6b96245836139eb16ff7 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/13154; lacks: an independent notification switch for assignee changes.
