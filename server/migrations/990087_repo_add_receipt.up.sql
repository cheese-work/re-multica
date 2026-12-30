-- old-version-safe: Existing proposal readers and writers don't require the nullable receipt fields.
ALTER TABLE agent_config_proposal
    ADD COLUMN IF NOT EXISTS applied_by UUID,
    ADD COLUMN IF NOT EXISTS applied_at TIMESTAMPTZ;
