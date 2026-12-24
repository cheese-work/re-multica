-- name: ListRuntimeFallbackEntries :many
-- Every ordered entry of every live agent, with what the fallback planner needs
-- to judge it. An empty agent_id lists all agents (the sweep). LEFT JOIN keeps
-- entries whose runtime is gone; they read as unusable.
SELECT p.agent_id, p.runtime_id, p.workspace_id, p.position::int AS position,
       p.healthy, p.health_changed_at, p.authorized_by,
       a.runtime_id AS current_runtime_id, a.owner_id AS agent_owner_id,
       (rt.id IS NOT NULL)::bool AS runtime_present,
       COALESCE(rt.status = 'online', false)::bool AS online,
       (rt.paused_at IS NOT NULL)::bool AS paused,
       rt.owner_id, rt.visibility, rt.shared_with,
       EXISTS (SELECT 1 FROM member m
               WHERE m.workspace_id = p.workspace_id AND m.user_id = p.authorized_by) AS authorizer_is_member
FROM agent_runtime_pool_member p
JOIN agent a ON a.id = p.agent_id AND a.workspace_id = p.workspace_id AND a.archived_at IS NULL
LEFT JOIN agent_runtime rt ON rt.id = p.runtime_id AND rt.workspace_id = p.workspace_id
WHERE p.position IS NOT NULL
  AND (sqlc.narg('agent_id')::uuid IS NULL OR p.agent_id = sqlc.narg('agent_id')::uuid)
ORDER BY p.agent_id, p.position, p.runtime_id;

-- name: SetRuntimeFallbackHealth :exec
UPDATE agent_runtime_pool_member
SET healthy = @healthy, health_changed_at = @changed_at
WHERE agent_id = @agent_id AND runtime_id = @runtime_id AND healthy <> @healthy;

-- name: GetLastRuntimeMove :one
SELECT * FROM agent_runtime_move
WHERE agent_id = @agent_id AND (applied OR NOT @applied_only::bool)
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: InsertRuntimeMove :exec
INSERT INTO agent_runtime_move (agent_id, created_at, workspace_id, from_runtime_id, to_runtime_id, reason, applied)
VALUES (@agent_id, @created_at, @workspace_id, @from_runtime_id, @to_runtime_id, @reason, @applied);
