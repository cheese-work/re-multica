CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_runtime_last_claim
    ON agent_task_queue (runtime_id, (coalesce(greatest(first_dispatched_at, dispatched_at), started_at)) DESC)
    WHERE coalesce(greatest(first_dispatched_at, dispatched_at), started_at) IS NOT NULL;
