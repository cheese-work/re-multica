-- Run before activation only. A workspace proposal prevents an unsafe rollback.
ALTER TABLE agent_config_proposal
    ALTER COLUMN target_agent_id SET NOT NULL,
    DROP COLUMN IF EXISTS operation,
    DROP COLUMN IF EXISTS expires_at,
    DROP COLUMN IF EXISTS approval_generation;
