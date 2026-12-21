-- Runtime pool per agent (RC-181 stage 1). Default off: an agent with no rows
-- keeps its single bound runtime, and no enqueue or claim path reads this yet.
-- No foreign keys: workspace teardown deletes rows; a deleted runtime's grant
-- stays and makes the pooled agent hold.
CREATE TABLE IF NOT EXISTS agent_runtime_pool_member (
    agent_id UUID NOT NULL,
    runtime_id UUID NOT NULL,
    workspace_id UUID NOT NULL,
    granted_tags TEXT[] NOT NULL DEFAULT '{}',
    exclusive_tags TEXT[] NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, runtime_id),
    CONSTRAINT agent_runtime_pool_member_exclusive_granted CHECK (exclusive_tags <@ granted_tags)
);
