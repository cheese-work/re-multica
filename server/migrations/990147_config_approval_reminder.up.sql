-- old-version-safe: adds a nullable cooldown that existing writers omit.
SET LOCAL lock_timeout = '2s';
ALTER TABLE agent_config_proposal ADD COLUMN reminder_next_at timestamptz;
