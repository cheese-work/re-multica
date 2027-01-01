CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_runtime_last_claim
    ON agent_task_queue (runtime_id, started_at DESC)
    WHERE started_at IS NOT NULL;
