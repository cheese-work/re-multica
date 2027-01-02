-- old-version-safe: Existing writers leave the nullable review task unassigned. The unique index covers only assigned reviews.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS agent_config_proposal_review_task ON agent_config_proposal (review_task_id) WHERE review_task_id IS NOT NULL;
