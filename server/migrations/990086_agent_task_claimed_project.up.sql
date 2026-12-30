ALTER TABLE agent_task_queue
    ADD COLUMN IF NOT EXISTS claimed_project_id uuid,
    ADD COLUMN IF NOT EXISTS issue_project_captured boolean NOT NULL DEFAULT false;
