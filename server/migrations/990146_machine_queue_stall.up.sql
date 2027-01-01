ALTER TABLE agent_queue_stall ADD COLUMN machine_key text;

UPDATE agent_queue_stall s
SET machine_key = s.workspace_id::text || '/' || coalesce((
    SELECT CASE WHEN r.owner_id IS NOT NULL AND r.runtime_mode = 'local'
                     AND nullif(btrim(r.metadata->>'host_id'), '') IS NOT NULL
                THEN r.owner_id::text || '/host/' || btrim(r.metadata->>'host_id')
                WHEN r.owner_id IS NOT NULL AND nullif(r.daemon_id, '') IS NOT NULL
                THEN r.owner_id::text || '/' || r.daemon_id ELSE r.id::text END
    FROM agent a JOIN agent_runtime r ON r.id = a.runtime_id AND r.workspace_id = a.workspace_id
    WHERE a.id = s.agent_id AND a.workspace_id = s.workspace_id
), 'agent/' || s.agent_id::text);

DELETE FROM agent_queue_stall s USING agent_queue_stall other
WHERE s.workspace_id = other.workspace_id AND s.machine_key = other.machine_key AND s.agent_id > other.agent_id;

ALTER TABLE agent_queue_stall ALTER COLUMN machine_key SET NOT NULL,
    DROP CONSTRAINT agent_queue_stall_pkey, ADD PRIMARY KEY (workspace_id, machine_key);
