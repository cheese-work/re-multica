-- Ordered runtime fallback. agent_runtime_pool_member (863) already holds one
-- row per (agent, runtime) and is cleaned up with its workspace, so an ordered
-- entry is a pool member with a position. A NULL position is not an entry.
--
-- Each entry holds the settings that differ per CLI. authorized_by is the
-- member who saved the entry; a move checks that this person and the agent's
-- owner may still use the runtime. healthy / health_changed_at are kept by the
-- fallback sweep so "stable for 10 minutes" survives a server restart.
ALTER TABLE agent_runtime_pool_member
    ADD COLUMN IF NOT EXISTS position INTEGER,
    ADD COLUMN IF NOT EXISTS model TEXT,
    ADD COLUMN IF NOT EXISTS thinking_level TEXT,
    ADD COLUMN IF NOT EXISTS service_tier TEXT,
    ADD COLUMN IF NOT EXISTS custom_args JSONB NOT NULL DEFAULT '[]',
    ADD COLUMN IF NOT EXISTS custom_args_sealed BYTEA,
    ADD COLUMN IF NOT EXISTS authorized_by UUID,
    ADD COLUMN IF NOT EXISTS healthy BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS health_changed_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- One row per runtime change of an agent that has an order. applied = false is
-- a move the log-only mode would have made. The newest applied row decides
-- whether automatic moves may continue: after 'manual' they stop until the
-- order is saved again ('order_saved'). No foreign keys; workspace teardown
-- deletes rows.
CREATE TABLE IF NOT EXISTS agent_runtime_move (
    agent_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    id UUID NOT NULL DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    from_runtime_id UUID,
    to_runtime_id UUID NOT NULL,
    reason TEXT NOT NULL,
    applied BOOLEAN NOT NULL,
    PRIMARY KEY (agent_id, created_at, id)
);
