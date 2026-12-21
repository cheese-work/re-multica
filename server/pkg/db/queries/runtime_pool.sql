-- Runtime pool per agent (RC-181 stage 1, inert: no enqueue or claim path
-- reads these yet).

-- name: UpsertAgentRuntimePoolMember :one
-- Grants a runtime to an agent's pool. Returns no row when the agent and the
-- runtime are not in the same workspace, so a grant cannot cross tenants.
INSERT INTO agent_runtime_pool_member (agent_id, runtime_id, workspace_id, granted_tags, exclusive_tags)
SELECT a.id, rt.id, a.workspace_id,
       COALESCE(@granted_tags::text[], '{}'), COALESCE(@exclusive_tags::text[], '{}')
FROM agent a
JOIN agent_runtime rt ON rt.workspace_id = a.workspace_id
WHERE a.id = @agent_id AND rt.id = @runtime_id
ON CONFLICT (agent_id, runtime_id) DO UPDATE
SET granted_tags = EXCLUDED.granted_tags,
    exclusive_tags = EXCLUDED.exclusive_tags,
    updated_at = now()
RETURNING *;

-- name: DeleteAgentRuntimePoolMember :exec
DELETE FROM agent_runtime_pool_member
WHERE agent_id = @agent_id AND runtime_id = @runtime_id;

-- name: ListAgentRuntimePoolCandidates :many
-- Every grant, with liveness, load and access. LEFT JOIN keeps grants whose
-- runtime is gone, so a pooled agent holds instead of reading as unpooled.
SELECT p.runtime_id, p.granted_tags, p.exclusive_tags,
       (rt.id IS NOT NULL)::bool AS runtime_present,
       rt.provider, rt.status, rt.last_seen_at, rt.max_concurrent_tasks,
       rt.owner_id, rt.visibility, rt.shared_with,
       (SELECT count(*) FROM agent_task_queue q
        WHERE q.runtime_id = p.runtime_id
          AND q.status IN ('dispatched', 'running', 'waiting_local_directory'))::int AS active_tasks
FROM agent_runtime_pool_member p
LEFT JOIN agent_runtime rt ON rt.id = p.runtime_id AND rt.workspace_id = p.workspace_id
WHERE p.agent_id = @agent_id AND p.workspace_id = @workspace_id
ORDER BY p.runtime_id;
