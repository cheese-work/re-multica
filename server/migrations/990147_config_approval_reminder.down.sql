SET LOCAL lock_timeout = '2s';
ALTER TABLE agent_config_proposal DROP COLUMN reminder_next_at;
