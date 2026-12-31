### stopped-issue-check · Wake or mark an issue in progress or Cheese Decision that nothing will move

- **Status:** delivered
- **Verdict:** public
- **PR:** #161
- **Upstream checked:** 6d0cae96ac11298e19b7aff6c2450bc84afbb7de 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/13937; lacks: completion-time recovery and long-timer condition advice; the related change only diagnoses active runs.
- **Gap:** An issue can stay in progress or in Cheese Decision with no unfinished run, no wakeup that can fire and no open question card. The stranded-wait list only reports wait statuses on request, so nothing acts and the board does not show it.
- **Reproduce:** Assign an issue to an agent, let its run finish without changing the status or arming a wakeup, and wait. No run starts and the card looks like any other.
- **Scope:** Off unless the workspace setting `stopped_issue_check` is `true`. A scheduler job starts one run of the responsible agent, then attaches the `Stopped (auto)` label, which board cards and list rows show even with labels hidden. No model call, no inbox notice, no schema change.
- **Retire when:** Upstream detects stopped in-progress issues and shows them on the board.
- **Rollback:** Turn the setting off so the next pass removes the label, then revert the PR.

Completed runs and failed runs with no retry left use the same opt-in for immediate recovery. The check covers `in_progress` issues and `todo` issues whose current agent has already had a completed or failed work run. An agent that has only answered comments on a `todo` issue leaves it queued. An atomic receipt allows one recovery per source run, respects durable waits and open children, and prevents recovery loops. The periodic check remains the fallback for `in_progress`. Long CLI timers advise existing condition flags without changing the schedule (RC-357).

Cheese Decision uses the same six-hour quiet period and periodic check. An open
card suppresses the check. An answered or dismissed card resets the decision
wait, so a previous signal cannot block recovery for that wait. The recovery
run asks with a question card or moves the issue to its next workflow status.
The check marks an issue with no responsible agent without starting a run.
