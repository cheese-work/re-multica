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

-- name: LockRunPresetCohort :exec
-- Outcomes, stops and resets of one Eco cohort; readers take it shared.
SELECT pg_advisory_xact_lock(hashtextextended(@cohort::text, 0));

-- name: LockRunPresetCohortShared :exec
SELECT pg_advisory_xact_lock_shared(hashtextextended(@cohort::text, 0));

-- name: GetRunPresetEcoEvidence :one
-- One cohort's trusted outcomes. untrusted counts outcomes whose recorder is
-- no longer a workspace owner or admin.
SELECT
    count(*) FILTER (WHERE o.kind = 'decision')::int AS first_decisions,
    count(*) FILTER (WHERE o.kind = 'decision' AND o.first_pass)::int AS first_pass_accepts,
    count(*) FILTER (WHERE o.kind = 'accepted')::int AS accepted,
    count(*) FILTER (WHERE o.kind = 'quality_reopen')::int AS quality_reopens,
    count(*) FILTER (WHERE m.user_id IS NULL)::int AS untrusted,
    EXISTS (SELECT 1 FROM run_preset_eco_stop s WHERE s.cohort = @cohort AND s.reset_at IS NULL) AS stopped
FROM agent_task_run_preset_outcome o
LEFT JOIN member m ON m.user_id = o.recorded_by AND m.workspace_id = o.workspace_id AND m.role IN ('owner', 'admin')
WHERE o.cohort = @cohort;

-- name: GetRunPresetOutcomeScope :one
-- claimed: the task was delivered at least once with its frozen preset.
SELECT sqlc.embed(p),
    EXISTS (SELECT 1 FROM agent_task_run_preset_attempt a WHERE a.task_id = p.task_id) AS claimed
FROM agent_task_run_preset p
WHERE p.task_id = $1;

-- name: ListRunPresetOutcomeKinds :many
SELECT kind FROM agent_task_run_preset_outcome WHERE cohort = $1 AND issue_id = $2;

-- name: CreateRunPresetOutcome :exec
-- A repeated outcome of one logical task writes nothing.
INSERT INTO agent_task_run_preset_outcome (cohort, issue_id, kind, first_pass, task_id, workspace_id, recorded_by)
VALUES (@cohort, @issue_id, @kind, @first_pass, @task_id, @workspace_id, @recorded_by)
ON CONFLICT DO NOTHING;

-- name: CreateRunPresetEcoStop :exec
INSERT INTO run_preset_eco_stop (cohort, workspace_id, reason) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING;

-- name: ResetRunPresetEcoStop :execrows
UPDATE run_preset_eco_stop SET reset_by = @reset_by, reset_at = now()
WHERE cohort = @cohort AND reset_at IS NULL;
