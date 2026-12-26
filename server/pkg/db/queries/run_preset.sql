-- name: LockAgentTaskForRunPreset :one
-- NO KEY UPDATE on the task alone serializes with claim's status update.
SELECT sqlc.embed(q), sqlc.embed(a), sqlc.embed(i)
FROM agent_task_queue q
JOIN agent a ON a.id = q.agent_id
JOIN issue i ON i.id = q.issue_id AND i.workspace_id = a.workspace_id
WHERE q.id = $1 AND q.chat_session_id IS NULL
FOR NO KEY UPDATE OF q;

-- name: LockIssueForRunPreset :one
-- SHARE blocks assignee and status changes until commit. SKIP LOCKED never
-- waits, so no lock order with claim forms; a busy issue cannot reserve.
SELECT * FROM issue WHERE id = $1 FOR SHARE SKIP LOCKED;

-- name: LockMemberForRunPreset :one
-- Holds the selector's role until commit. Unknown roles are no membership.
SELECT * FROM member
WHERE user_id = $1 AND workspace_id = $2 AND role IN ('owner', 'admin', 'member', 'guest')
FOR SHARE;

-- name: CreateAgentTaskRunPreset :one
-- No row on a task or canary conflict, leaving the transaction usable.
INSERT INTO agent_task_run_preset (
    task_id, workspace_id, agent_id, issue_id, runtime_id, work, tier, reason,
    policy_revision, preset_revision, model, effort, servers, limits,
    launch_digest, canary_cohort, selected_by, expires_at
) VALUES (
    @task_id, @workspace_id, @agent_id, @issue_id, @runtime_id, @work, @tier, @reason,
    @policy_revision, @preset_revision, @model, @effort, @servers, @limits,
    @launch_digest, sqlc.narg('canary_cohort'), @selected_by, @expires_at
)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: GetAgentTaskRunPreset :one
SELECT * FROM agent_task_run_preset WHERE task_id = $1;

-- name: CreateAgentTaskRunPresetAttempt :one
-- Copies the task's reservation for one claim generation. No row when that
-- generation already has one. Only the first attempt consumes the budget; the
-- caller holds the task row, so attempts of one task never insert at once.
INSERT INTO agent_task_run_preset_attempt (
    task_id, dispatched_at, workspace_id, runtime_id, tier, model, effort,
    servers, limits, launch_digest, policy_revision, preset_revision, consumes_budget
)
SELECT p.task_id, @dispatched_at, p.workspace_id, p.runtime_id, p.tier, p.model, p.effort,
    p.servers, p.limits, p.launch_digest, p.policy_revision, p.preset_revision,
    NOT EXISTS (SELECT 1 FROM agent_task_run_preset_attempt a WHERE a.task_id = p.task_id)
FROM agent_task_run_preset p
WHERE p.task_id = @task_id
ON CONFLICT DO NOTHING
RETURNING *;

-- name: ListLatestRunPresetAttemptsByTaskIDs :many
-- The preset each task's latest claim ran on, for the comment header label.
-- Only called with task IDs the caller already read through an authorized scope.
SELECT DISTINCT ON (task_id) task_id, tier, effort
FROM agent_task_run_preset_attempt
WHERE task_id = ANY(sqlc.arg(task_ids)::uuid[])
ORDER BY task_id, dispatched_at DESC;

-- name: GetRunPresetClaimSnapshot :one
-- One statement, so the reservation and its scope, the task, agent and issue,
-- the workspace policy and the selector's role come from a single snapshot: a
-- concurrent commit is seen entirely or not at all. NO KEY UPDATE on the task
-- alone, as in LockAgentTaskForRunPreset.
SELECT sqlc.embed(p), sqlc.embed(q), sqlc.embed(a), sqlc.embed(i),
    w.settings AS workspace_settings, m.role AS selector_role
FROM agent_task_run_preset p
JOIN agent_task_queue q ON q.id = p.task_id AND q.chat_session_id IS NULL
JOIN agent a ON a.id = q.agent_id
JOIN issue i ON i.id = q.issue_id AND i.workspace_id = a.workspace_id
JOIN workspace w ON w.id = a.workspace_id
LEFT JOIN member m ON m.user_id = p.selected_by AND m.workspace_id = p.workspace_id
    AND m.role IN ('owner', 'admin', 'member', 'guest')
WHERE p.task_id = $1
FOR NO KEY UPDATE OF q;
