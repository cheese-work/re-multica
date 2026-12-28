### stopped-issue-check · Wake or mark an in-progress issue that nothing will move

- **Status:** delivered
- **Verdict:** public
- **PR:** #161
- **Upstream checked:** eec63d913dfb7a1232e48b514c738de6f8ec41e1 2026-12-27; nearest: https://github.com/multica-ai/multica/pull/13937; lacks: completion-time recovery and long-timer condition advice; the related change only diagnoses active runs.
- **Gap:** An issue can stay in progress with no unfinished run, no wakeup that can fire and no open question card. The stranded-wait list only reports wait statuses on request, so nothing acts and the board does not show it.
- **Reproduce:** Assign an issue to an agent, let its run finish without changing the status or arming a wakeup, and wait. No run starts and the card looks like any other.
- **Scope:** Off unless the workspace setting `stopped_issue_check` is `true`. A scheduler job starts one run of the responsible agent, then attaches the `Stopped (auto)` label, which board cards and list rows show even with labels hidden. No model call, no inbox notice, no schema change.
- **Retire when:** Upstream detects stopped in-progress issues and shows them on the board.
- **Rollback:** Turn the setting off so the next pass removes the label, then revert the PR.

Completed runs use the same opt-in immediately: an atomic receipt allows one recovery per source run, guards durable waits and open children, and prevents recovery loops. The periodic check remains the fallback. Long CLI timers advise existing condition flags without changing the schedule (RC-357).
