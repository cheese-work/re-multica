ALTER TABLE agent_config_proposal
    ADD COLUMN approved_by uuid,
    ADD COLUMN approval_period_id uuid;
