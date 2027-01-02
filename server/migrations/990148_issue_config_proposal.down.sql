-- Preserve existing issue proposals during rollback and restrict new legacy writes.
ALTER TABLE agent_config_proposal
    DROP CONSTRAINT IF EXISTS agent_config_proposal_source_kind_check,
    ADD CONSTRAINT agent_config_proposal_source_kind_check CHECK (source_kind IN ('comment', 'chat_message')) NOT VALID;
