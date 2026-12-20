-- Runtime pool per agent (RC-181 stage 1). Each row lets one more runtime in
-- the agent's workspace serve that agent. granted_tags are operator-approved
-- capability tags (role:* or has:*); exclusive_tags, when set, keep the runtime
-- out of general fallback so it only takes work that requires one of them.
--
-- Default off: an agent with no rows keeps today's single bound runtime, and
-- nothing on the enqueue or claim path reads this table yet. No foreign keys:
-- workspace teardown deletes the rows, and a deleted agent or runtime simply
-- stops matching the candidate join.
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
