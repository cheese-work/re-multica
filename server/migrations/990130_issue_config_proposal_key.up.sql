CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS agent_config_proposal_issue_key
ON agent_config_proposal (workspace_id, source_id, request_key) WHERE source_kind = 'issue';
