-- Open queue incidents outlive inbox archival and server restarts.
CREATE TABLE agent_queue_stall (
    workspace_id uuid NOT NULL,
    agent_id uuid NOT NULL,
    PRIMARY KEY (workspace_id, agent_id)
);
