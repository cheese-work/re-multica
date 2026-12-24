ALTER TABLE agent_runtime
    DROP COLUMN IF EXISTS pause_reason,
    DROP COLUMN IF EXISTS paused_at;
