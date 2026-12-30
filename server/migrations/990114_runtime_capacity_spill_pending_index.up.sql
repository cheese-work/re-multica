CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_task_capacity_spill_pending ON agent_task_queue (runtime_id, agent_id)
WHERE capacity_spilled_at IS NOT NULL AND status IN ('queued', 'deferred');
