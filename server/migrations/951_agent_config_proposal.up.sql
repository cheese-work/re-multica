-- A pending agent configuration change proposed by an agent run. Creating one
-- never changes the target agent; a separate human decision applies it.
-- Relationships and workspace deletion are application-managed.
CREATE TABLE IF NOT EXISTS agent_config_proposal (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    target_agent_id UUID NOT NULL,
    requester_agent_id UUID NOT NULL,
    task_id UUID NOT NULL,
    source_kind TEXT NOT NULL CHECK (source_kind IN ('comment', 'chat_message')),
    source_id UUID NOT NULL,
    request_key TEXT NOT NULL,
    input_digest TEXT NOT NULL,
    changes JSONB NOT NULL,
    reason TEXT NOT NULL,
    before_hash TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, task_id, request_key)
);
