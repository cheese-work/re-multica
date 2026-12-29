-- Remove pilot credentials before dropping their purpose so rollback cannot broaden them.
DELETE FROM task_token WHERE purpose = 'pilot';
DELETE FROM daemon_token WHERE purpose = 'pilot';

ALTER TABLE task_token DROP CONSTRAINT task_token_pilot_scope,
    DROP COLUMN purpose, DROP COLUMN pilot_runtime_id, DROP COLUMN pilot_generation;
ALTER TABLE daemon_token DROP CONSTRAINT daemon_token_pilot_scope,
    DROP COLUMN purpose, DROP COLUMN pilot_runtime_id, DROP COLUMN pilot_generation;
ALTER TABLE agent_runtime DROP COLUMN pilot_generation;
