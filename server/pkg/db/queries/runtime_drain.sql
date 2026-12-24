-- name: ListMachineRuns :many
-- Runs a machine holds now, plus those that ended there since it was paused.
-- owner_id narrows it to one member's runtimes, as for a machine-wide pause.
-- next is the run that takes over: a rerun of this one that was not cancelled.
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
ORDER BY t.created_at, t.id
LIMIT 200;
