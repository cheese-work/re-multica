CREATE TABLE runtime_queue_stall (
    workspace_id uuid NOT NULL,
    machine_key text NOT NULL,
    agent_id uuid NOT NULL,
    affected_agents text NOT NULL,
    PRIMARY KEY (workspace_id, machine_key)
);
