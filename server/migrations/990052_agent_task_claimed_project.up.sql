ALTER TABLE agent_task_queue ADD COLUMN IF NOT EXISTS claimed_project_id uuid;
