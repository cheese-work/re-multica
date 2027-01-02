-- old-version-safe: Adds a concurrent index on the existing verification task context.
CREATE INDEX CONCURRENTLY IF NOT EXISTS agent_task_queue_code_verification_workspace_idx
ON agent_task_queue ((context->>'workspace_id')) WHERE context->>'code_verification' = 'true';
