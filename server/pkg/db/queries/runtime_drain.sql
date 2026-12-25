-- name: ListMachineRuns :many
-- Runs a machine holds now, plus those that ended there since it was paused.
-- owner_id narrows it to one member's runtimes, as for a machine-wide pause.
-- next is the run that takes over: a rerun of this one that was not cancelled.
-- No LIMIT: the drain hands over only what this returns.
WITH machine AS (
    SELECT m.id, m.paused_at FROM agent_runtime m
    WHERE m.workspace_id = @workspace_id AND m.daemon_id = @daemon_id::text
      AND (sqlc.narg('owner_id')::uuid IS NULL OR m.owner_id = sqlc.narg('owner_id')::uuid)
), run AS (
    SELECT t.id FROM machine m JOIN agent_task_queue t ON t.runtime_id = m.id
    WHERE t.status IN ('dispatched', 'running', 'waiting_local_directory')
    UNION ALL
    SELECT t.id FROM machine m JOIN agent_task_queue t ON t.runtime_id = m.id
    WHERE t.status IN ('completed', 'failed', 'cancelled') AND t.completed_at >= m.paused_at
)
SELECT sqlc.embed(t), sqlc.embed(a),
       i.number AS issue_number, i.title AS issue_title,
       (rt.paused_at IS NOT NULL)::bool AS paused,
       (cap.capability IS NOT NULL)::bool AS can_steer,
       EXISTS (SELECT 1 FROM agent_task_queue p
               WHERE p.issue_id = t.issue_id AND p.agent_id = t.agent_id
                 AND p.status IN ('queued', 'dispatched', 'deferred'))::bool AS has_pending,
       next.id AS next_id, next.runtime_id AS next_runtime_id
FROM run
JOIN agent_task_queue t ON t.id = run.id
JOIN agent_runtime rt ON rt.id = t.runtime_id
JOIN agent a ON a.id = t.agent_id
LEFT JOIN issue i ON i.id = t.issue_id
LEFT JOIN task_supplement_capability cap ON cap.task_id = t.id AND cap.capability = 'task-supplement-v1'
LEFT JOIN LATERAL (
    SELECT n.id, n.runtime_id FROM agent_task_queue n
    WHERE n.issue_id = t.issue_id AND n.rerun_of_task_id = t.id AND n.status <> 'cancelled'
    ORDER BY n.created_at DESC, n.id DESC
    LIMIT 1
) next ON true
ORDER BY t.created_at, t.id;


-- name: RunStaysWithProjectFolder :one
-- Whether the claim would hold back the run's successor (see
-- runtime_fallback_holds_task) once the agent moved to the backup by itself.
-- That move has not happened yet, and the agent's own machine counts even before
-- it is in the order. Without a backup, a folder on this machine is enough.
SELECT CASE WHEN a.runtime_id = sqlc.narg('backup_runtime_id')::uuid
    THEN runtime_fallback_holds_task(a.id, a.runtime_id, i.id, NULL, NULL)
    ELSE COALESCE((
        SELECT bool_and(here.id IS NULL)
        FROM project_resource pr
        JOIN agent_runtime owner ON owner.workspace_id = a.workspace_id AND owner.daemon_id = pr.resource_ref->>'daemon_id'
        LEFT JOIN agent_runtime here ON here.id = sqlc.narg('backup_runtime_id')::uuid AND here.daemon_id = owner.daemon_id
        WHERE pr.resource_type = 'local_directory' AND pr.project_id = i.project_id
          AND (owner.id = a.runtime_id OR EXISTS (
              SELECT 1 FROM agent_runtime_pool_member p
              WHERE p.agent_id = a.id AND p.runtime_id = owner.id AND p.position IS NOT NULL))
    ), false) END::bool AS stays
FROM agent a, issue i
WHERE a.id = @agent_id AND i.id = @issue_id;

-- name: LockRunForHandOver :one
-- Keeps the run from ending, and so from queueing its retry, until the caller
-- commits.
SELECT id FROM agent_task_queue WHERE id = @id AND status = 'running' FOR UPDATE;

-- name: GetRunHandOverState :one
-- Read after the lock, in its own statement, to see what committed before it.
SELECT EXISTS (SELECT 1 FROM agent_task_queue p
               WHERE p.issue_id = t.issue_id AND p.agent_id = t.agent_id
                 AND p.status IN ('queued', 'dispatched', 'deferred'))::bool AS has_pending,
       EXISTS (SELECT 1 FROM task_supplement s
               WHERE s.task_id = t.id AND s.client_request_id = t.id)::bool AS asked
FROM agent_task_queue t WHERE t.id = @id;
