-- A paused runtime finishes the work it already holds and takes no new work.
-- NULL paused_at means not paused, so every existing row keeps its behavior.
-- The registration and heartbeat upserts do not write these columns, so a
-- daemon restart never clears a pause. Both ADD COLUMNs are catalog-only.
ALTER TABLE agent_runtime
    ADD COLUMN IF NOT EXISTS paused_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS pause_reason TEXT;
