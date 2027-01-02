CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS agent_config_proposal_review_task ON agent_config_proposal (review_task_id) WHERE review_task_id IS NOT NULL;
