### comment-quiet-window · Wait for a comment burst to end before starting its run

- **Status:** delivered
- **Verdict:** public
- **PR:** #182
- **Gap:** Comments merge into a run only while it is queued. A daemon claims the first comment of a burst at once, so the follow-ups start a second run.
- **Reproduce:** With an idle agent, post two comments on its issue a few seconds apart. Two runs start.
- **Scope:** New comment runs carry `agent_task_queue.not_before` (10 seconds, `MULTICA_COMMENT_QUIET_WINDOW`), restarted by each merged comment and capped at one minute. Urgent issues and reruns claim at once. Webhook autopilot runs never merge, so they do not wait.
- **Retire when:** Upstream debounces comment-triggered runs.
- **Rollback:** Set `MULTICA_COMMENT_QUIET_WINDOW=0`, or revert the PR; the column is nullable and unused by older builds.
