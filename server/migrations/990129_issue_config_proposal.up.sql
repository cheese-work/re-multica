-- old-version-safe: Existing writers always supply task and requester IDs and keep the comment or chat source. The old queries use the unchanged task-based replay key and verify the task source before any decision.
ALTER TABLE agent_config_proposal
    ALTER COLUMN task_id DROP NOT NULL,
    ALTER COLUMN requester_agent_id DROP NOT NULL,
    DROP CONSTRAINT agent_config_proposal_source_kind_check,
    ADD CONSTRAINT agent_config_proposal_source_kind_check CHECK (
        (source_kind IN ('comment', 'chat_message') AND task_id IS NOT NULL AND requester_agent_id IS NOT NULL)
        OR (source_kind = 'issue' AND task_id IS NULL AND requester_agent_id IS NULL
            AND operation IS NOT NULL AND operation = 'workspace.settings.patch.v1')
    ) NOT VALID;
