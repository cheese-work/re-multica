### agent-issue-deadline · Set and show deadlines for agent-owned work

- **Status:** delivered
- **Verdict:** public
- **PR:** #700
- **Gap:** An issue run can begin without a grounded due date, and the agent cannot see the current deadline in its run prompt.
- **Reproduce:** Claim a run for an agent-owned active issue with no date and a recent completion history. Check that the issue has a due date and the prompt shows its basis and time remaining.
- **Retire when:** Upstream sets, shows, and tracks per-issue deadlines for agent work.
- **Rollback:** Revert the PR. Existing issue calendar dates remain available.
- **Upstream checked:** c9f114ce1b82b87cd49e019861721d117f12c539 2026-12-31; nearest: https://github.com/multica-ai/multica/pull/13938; lacks: historical estimates at run delivery, deadline prompt context, and one overdue wake per deadline.
