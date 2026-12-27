-- name: RecordWorkflowStepPresetAttempt :exec
-- Display metadata for the model/effort applied by the workflow claim path.
-- This is not a reservation and does not consume a preset budget.
INSERT INTO agent_task_run_preset_attempt (
 task_id, dispatched_at, workspace_id, runtime_id, tier, model, effort,
 servers, limits, launch_digest, policy_revision, preset_revision, consumes_budget
) VALUES ($1, $2, $3, $4, $5, $6, $7, '[]', '{}', '', $8, $9, false)
ON CONFLICT DO NOTHING;

-- name: ListWorkflowStepPresetLabels :many
-- Match the current claim generation; an older preset must not label a retry
-- that now runs without one. Callers already authorized these task IDs.
SELECT a.task_id, a.tier, a.effort
FROM agent_task_run_preset_attempt a
JOIN agent_task_queue q ON q.id = a.task_id AND q.dispatched_at = a.dispatched_at
WHERE a.task_id = ANY(sqlc.arg(task_ids)::uuid[]);
