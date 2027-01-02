DROP INDEX agent_config_proposal_review_due;
DROP INDEX agent_config_proposal_review_task;
ALTER TABLE agent_config_proposal DROP COLUMN review_next_at, DROP COLUMN review_task_id, DROP COLUMN review_verdict;

DELETE FROM task_token WHERE purpose = 'config_review';
ALTER TABLE task_token DROP CONSTRAINT task_token_pilot_scope,
    ADD CONSTRAINT task_token_pilot_scope CHECK (
        (purpose = 'standard' AND pilot_runtime_id IS NULL AND pilot_generation IS NULL)
        OR (purpose = 'pilot' AND pilot_runtime_id IS NOT NULL
            AND pilot_generation IS NOT NULL AND pilot_generation > 0)
    ) NOT VALID;
