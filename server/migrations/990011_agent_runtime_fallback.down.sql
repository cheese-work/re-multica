DROP TABLE IF EXISTS agent_runtime_move;
ALTER TABLE agent_runtime_pool_member
    DROP COLUMN IF EXISTS position,
    DROP COLUMN IF EXISTS model,
    DROP COLUMN IF EXISTS thinking_level,
    DROP COLUMN IF EXISTS service_tier,
    DROP COLUMN IF EXISTS custom_args,
    DROP COLUMN IF EXISTS custom_args_sealed,
    DROP COLUMN IF EXISTS authorized_by,
    DROP COLUMN IF EXISTS healthy,
    DROP COLUMN IF EXISTS health_changed_at;
