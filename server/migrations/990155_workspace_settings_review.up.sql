-- old-version-safe: Proposal columns are nullable. The task token check preserves existing standard and pilot token inserts. Older servers refuse the new scoped token purpose.
ALTER TABLE agent_config_proposal
    ADD COLUMN review_next_at timestamptz,
    ADD COLUMN review_task_id uuid,
    ADD COLUMN review_verdict jsonb;

CREATE UNIQUE INDEX agent_config_proposal_review_task ON agent_config_proposal (review_task_id)
    WHERE review_task_id IS NOT NULL;
CREATE INDEX agent_config_proposal_review_due ON agent_config_proposal (review_next_at, id)
    WHERE status = 'pending' AND review_verdict IS NULL AND review_next_at IS NOT NULL;

ALTER TABLE task_token DROP CONSTRAINT task_token_pilot_scope,
    ADD CONSTRAINT task_token_pilot_scope CHECK (
        (purpose IN ('standard', 'config_review') AND pilot_runtime_id IS NULL AND pilot_generation IS NULL)
        OR (purpose = 'pilot' AND pilot_runtime_id IS NOT NULL
            AND pilot_generation IS NOT NULL AND pilot_generation > 0)
    ) NOT VALID;
