DELETE FROM agent_queue_stall s USING agent_queue_stall other
WHERE s.workspace_id = other.workspace_id AND s.agent_id = other.agent_id AND s.machine_key > other.machine_key;

ALTER TABLE agent_queue_stall DROP CONSTRAINT agent_queue_stall_pkey,
    ADD PRIMARY KEY (workspace_id, agent_id), DROP COLUMN machine_key;
