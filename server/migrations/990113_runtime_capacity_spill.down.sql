ALTER TABLE agent_task_queue
    DROP COLUMN capacity_spill_from_runtime_id,
    DROP COLUMN capacity_spilled_at;
