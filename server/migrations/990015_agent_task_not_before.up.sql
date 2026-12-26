-- Quiet window for comment runs: a queued task is not claimable before this time.
ALTER TABLE agent_task_queue ADD COLUMN IF NOT EXISTS not_before TIMESTAMPTZ;
