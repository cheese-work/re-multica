-- old-version-safe: Legacy writers still supply target_agent_id and omit the new nullable columns. Legacy readers look up their own request key and keep their digest check.
ALTER TABLE agent_config_proposal
    ALTER COLUMN target_agent_id DROP NOT NULL,
    ADD COLUMN IF NOT EXISTS operation TEXT,
    ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS approval_generation TEXT;
