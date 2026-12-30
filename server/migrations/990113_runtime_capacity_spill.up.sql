ALTER TABLE agent_task_queue
    ADD COLUMN capacity_spill_from_runtime_id uuid,
    ADD COLUMN capacity_spilled_at timestamptz;
