### status-wait-step-binding · Let a run woken by a status wait move the issue on

- **Status:** delivered
- **Verdict:** public
- **PR:** #150
- **Gap:** A wakeup run keeps the workflow step of the run that registered it. A status wait fires only after that step was left, so the woken run is refused every status change with `workflow_step_moved`.
- **Reproduce:** At the pin, `server/internal/handler/issue_wakeup_status_step_test.go` fails: the run woken by the wait gets 409 when it moves the issue on.
- **Scope:** `CreateWakeupTask` binds the run of a fired status wait to the awaited status. Other wakeups, retries and comment runs keep their binding, and the run is still refused once the issue leaves that status.
- **Retire when:** Upstream binds a fired status wait to a current step.
- **Rollback:** Revert the query change and regenerate; no schema or data change.
