-- name: ListRuntimeCapacityObservationWorkspaces :many
SELECT id,
       COALESCE(settings->'runtime_capacity_spill_observe' = 'true'::jsonb, false)::bool AS observe,
       COALESCE(settings->'runtime_capacity_spill_enabled' = 'true'::jsonb, false)::bool AS spill
FROM workspace
WHERE settings->'runtime_capacity_spill_observe' = 'true'::jsonb
   OR settings->'runtime_capacity_spill_enabled' = 'true'::jsonb
ORDER BY id;

-- name: ListRuntimeCapacityWaits :many
-- Read queued rows only after a fresh slot report says the source is full.
-- Include ineligible waits so the observation can explain a zero yield.
SELECT t.id, t.agent_id, COALESCE(t.fire_at, t.created_at)::timestamptz AS queued_at,
       (provider_wait_reason(t, source) IS NULL)::bool AS provider_admitted,
       (CASE
         WHEN t.capacity_spilled_at IS NOT NULL THEN 'already_spilled'
         WHEN t.pilot_runtime_id IS NOT NULL THEN 'pilot_pinned'
         WHEN a.runtime_id IS DISTINCT FROM t.runtime_id THEN 'binding_changed'
         WHEN t.started_at IS NOT NULL OR t.dispatched_at IS NOT NULL
              OR t.first_dispatched_at IS NOT NULL OR t.prepare_lease_expires_at IS NOT NULL THEN 'previously_dispatched'
         WHEN t.session_id IS NOT NULL OR t.work_dir IS NOT NULL OR t.durable_work_dir IS NOT NULL THEN 'session_or_workdir'
         WHEN t.issue_id IS NULL OR i.id IS NULL OR t.chat_session_id IS NOT NULL OR t.autopilot_run_id IS NOT NULL
              OR t.doc_id IS NOT NULL OR t.retry_of_task_id IS NOT NULL OR t.rerun_of_task_id IS NOT NULL
              OR t.parent_task_id IS NOT NULL OR t.context->>'wakeup_id' IS NOT NULL THEN 'not_fresh_issue_run'
         WHEN t.not_before > now() THEN 'not_due'
         WHEN EXISTS (SELECT 1 FROM project_resource p WHERE p.project_id = i.project_id
                      AND p.resource_type = 'local_directory') THEN 'project_folder'
         WHEN EXISTS (SELECT 1 FROM agent_task_run_preset p WHERE p.task_id = t.id) THEN 'runtime_preset'
         WHEN EXISTS (SELECT 1 FROM agent_task_queue active
                      WHERE active.issue_id = t.issue_id AND active.agent_id = t.agent_id
                        AND active.status IN ('dispatched', 'running', 'waiting_local_directory')) THEN 'issue_busy'
         WHEN (SELECT count(*) FROM agent_task_queue active WHERE active.agent_id = t.agent_id
               AND active.status IN ('dispatched', 'running', 'waiting_local_directory')) >= a.max_concurrent_tasks THEN 'agent_full'
         WHEN EXISTS (SELECT 1 FROM agent_task_queue previous
                      WHERE previous.issue_id = t.issue_id AND previous.agent_id = t.agent_id AND previous.id <> t.id
                        AND (previous.session_id IS NOT NULL OR previous.work_dir IS NOT NULL
                             OR previous.durable_work_dir IS NOT NULL)) THEN 'session_or_workdir'
         ELSE ''
       END)::text AS blocker
FROM agent_task_queue t
JOIN agent_runtime source ON source.id = t.runtime_id
JOIN agent a ON a.id = t.agent_id
LEFT JOIN issue i ON i.id = t.issue_id AND i.workspace_id = a.workspace_id
WHERE t.status = 'queued' AND t.runtime_id = @runtime_id
  AND (sqlc.narg('task_id')::uuid IS NULL OR t.id = sqlc.narg('task_id'))
  AND a.workspace_id = @workspace_id AND a.archived_at IS NULL
ORDER BY t.created_at, t.id;

-- name: LockWorkspaceForCapacitySpill :one
SELECT id FROM workspace
WHERE id = $1 AND NOT stopped AND settings->'runtime_capacity_spill_enabled' = 'true'::jsonb
FOR NO KEY UPDATE;

-- name: LockCapacitySpillRuntimes :many
SELECT * FROM agent_runtime WHERE workspace_id = @workspace_id AND id = ANY(@runtime_ids::uuid[])
ORDER BY id FOR NO KEY UPDATE NOWAIT;

-- name: LockCapacitySpillTask :one
SELECT id FROM agent_task_queue WHERE id = $1 AND status = 'queued' FOR NO KEY UPDATE NOWAIT;

-- name: MoveCapacitySpillTask :one
UPDATE agent_task_queue
SET runtime_id = @target_runtime_id, capacity_spill_from_runtime_id = runtime_id,
    capacity_spilled_at = statement_timestamp(),
    force_fresh_session = force_fresh_session OR @checkout_sha::text <> '',
    context = COALESCE(context, '{}'::jsonb) || jsonb_build_object('capacity_spill_reason', @spill_reason::text,
        'capacity_checkout_sha', @checkout_sha::text, 'capacity_checkout_url', @checkout_url::text,
        'capacity_checkout_branch', @checkout_branch::text, 'capacity_was_fresh', force_fresh_session)
WHERE id = @task_id AND status = 'queued' AND runtime_id = @source_runtime_id
  AND capacity_spilled_at IS NULL
  AND lock_task_owner_rows(agent_id, issue_id, @target_runtime_id)
RETURNING *;

-- name: ReturnUnavailableCapacitySpills :many
-- The current binding and runtime order are serialized by the agent row.
-- Skip contended rows so claims, rebinds and teardown can finish first.
WITH candidates AS MATERIALIZED (
    SELECT t.id, a.runtime_id
    FROM agent_task_queue t
    JOIN agent a ON a.id = t.agent_id AND a.archived_at IS NULL
    JOIN issue i ON i.id = t.issue_id AND i.workspace_id = a.workspace_id
    JOIN workspace w ON w.id = a.workspace_id
    JOIN agent_runtime current_runtime ON current_runtime.id = a.runtime_id
        AND current_runtime.workspace_id = a.workspace_id AND current_runtime.pilot_generation IS NULL
    LEFT JOIN agent_runtime peer ON peer.id = t.runtime_id AND peer.workspace_id = a.workspace_id
    WHERE t.status IN ('queued', 'deferred') AND t.started_at IS NULL AND t.pilot_runtime_id IS NULL
      AND t.capacity_spilled_at IS NOT NULL AND t.capacity_spill_from_runtime_id IS NOT NULL
      AND (peer.status IS DISTINCT FROM 'online' OR peer.paused_at IS NOT NULL
          OR (peer.provider <> current_runtime.provider AND provider_wait_reason(t, peer) IS NOT NULL
              AND provider_wait_reason(t, current_runtime) IS NULL)
          OR NOT EXISTS (
          SELECT 1 FROM agent_runtime_pool_member entry
          JOIN member m ON m.user_id = entry.authorized_by AND m.workspace_id = entry.workspace_id
          WHERE entry.agent_id = a.id AND entry.runtime_id = t.runtime_id
            AND entry.workspace_id = a.workspace_id AND entry.position IS NOT NULL
            AND cardinality(entry.exclusive_tags) = 0
      ))
    ORDER BY t.created_at, t.id
    LIMIT 100
    FOR SHARE OF a SKIP LOCKED
    FOR KEY SHARE OF i, w, current_runtime SKIP LOCKED
    FOR NO KEY UPDATE OF t SKIP LOCKED
)
UPDATE agent_task_queue t
-- Keep the timestamp as the once-per-run guard. Clear the active route so
-- subsequent rebinds, claims and history use the ordinary binding again.
SET runtime_id = candidates.runtime_id, capacity_spill_from_runtime_id = NULL,
    force_fresh_session = CASE WHEN t.context->>'capacity_checkout_sha' <> ''
        THEN t.context->'capacity_was_fresh' = 'true'::jsonb ELSE t.force_fresh_session END
FROM candidates
WHERE t.id = candidates.id
RETURNING t.*;

-- name: CapacitySpillMachineLoad :one
SELECT count(*) FILTER (WHERE t.status IN ('dispatched', 'running', 'waiting_local_directory')) AS active,
       count(*) FILTER (WHERE t.capacity_spilled_at IS NOT NULL AND t.capacity_spill_from_runtime_id IS NOT NULL
                         AND t.status IN ('queued', 'deferred')) AS reserved
FROM agent_runtime r
JOIN agent_task_queue t ON t.runtime_id = r.id
WHERE r.workspace_id = @workspace_id AND r.owner_id = @owner_id AND r.daemon_id = @daemon_id
  AND (t.status IN ('dispatched', 'running', 'waiting_local_directory')
       OR (t.capacity_spilled_at IS NOT NULL AND t.capacity_spill_from_runtime_id IS NOT NULL
           AND t.status IN ('queued', 'deferred')));

-- name: GetCapacitySpillAuthorizer :one
SELECT p.authorized_by FROM agent_runtime_pool_member p
JOIN member m ON m.user_id = p.authorized_by AND m.workspace_id = p.workspace_id
WHERE p.agent_id = @agent_id AND p.runtime_id = @runtime_id AND p.workspace_id = @workspace_id
  AND p.position IS NOT NULL AND cardinality(p.exclusive_tags) = 0;

-- name: CapacityCheckoutProbe :one
-- One known local checkout and one project repository. Ambiguous history
-- cannot establish that moving a follow-up leaves no work behind.
SELECT t.id, t.issue_id, prev.id AS prior_id, prev.work_dir,
       (p.resource_ref->>'url')::text AS repo_url
FROM agent_task_queue t
JOIN agent a ON a.id=t.agent_id
JOIN workspace w ON w.id=a.workspace_id
JOIN issue i ON i.id=t.issue_id AND i.workspace_id=w.id
JOIN project_resource p ON p.project_id=i.project_id AND p.resource_type='github_repo'
JOIN agent_task_queue prev ON prev.agent_id=t.agent_id AND prev.issue_id=t.issue_id AND prev.id<>t.id
WHERE t.status='queued' AND t.runtime_id = @runtime_id AND t.runtime_id=a.runtime_id
  AND w.settings->'runtime_capacity_spill_enabled'='true'::jsonb AND NOT w.stopped
  AND (sqlc.narg('task_id')::uuid IS NULL OR t.id=sqlc.narg('task_id'))
  AND t.capacity_spilled_at IS NULL AND t.started_at IS NULL AND t.first_dispatched_at IS NULL
  AND t.session_id IS NULL AND t.work_dir IS NULL AND t.durable_work_dir IS NULL
  AND prev.runtime_id=t.runtime_id AND prev.status='completed' AND prev.session_id IS NOT NULL
  AND prev.work_dir IS NOT NULL AND prev.durable_work_dir IS NULL
  AND NOT EXISTS (SELECT 1 FROM agent_task_queue other WHERE other.agent_id=t.agent_id
    AND other.issue_id=t.issue_id AND other.id NOT IN (prev.id,t.id)
    AND (other.work_dir IS NOT NULL OR other.session_id IS NOT NULL OR other.durable_work_dir IS NOT NULL)
    AND (other.work_dir IS DISTINCT FROM prev.work_dir OR other.runtime_id IS DISTINCT FROM prev.runtime_id
         OR other.durable_work_dir IS NOT NULL OR other.status <> 'completed'))
  AND COALESCE(p.resource_ref->>'ref','')='' AND p.resource_ref->>'url' LIKE 'https://github.com/%'
  AND NOT EXISTS (SELECT 1 FROM project_resource other WHERE other.project_id=i.project_id
    AND other.id<>p.id AND other.resource_type IN ('github_repo','local_directory'))
-- Wrap after the last attempted task, even if its daemon returned no proof.
ORDER BY (t.created_at,t.id) <= (SELECT last_task.created_at,last_task.id FROM agent_task_queue last_task
                                WHERE last_task.id = sqlc.narg('after_id')::uuid AND last_task.runtime_id=t.runtime_id),
         t.created_at,t.id,prev.created_at DESC,prev.id DESC LIMIT 1;

-- name: NoteUnverifiedCheckout :exec
UPDATE agent_task_queue
SET context = COALESCE(context, '{}'::jsonb) || '{"capacity_spill_reason":"checkout_unverified"}'::jsonb
WHERE id = @task_id AND status = 'queued' AND runtime_id = @runtime_id
  AND started_at IS NULL AND capacity_spilled_at IS NULL
  AND context->>'capacity_spill_reason' IS DISTINCT FROM 'checkout_unverified';
