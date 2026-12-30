ALTER TABLE agent_task_queue
    DROP COLUMN IF EXISTS issue_project_captured,
    DROP COLUMN IF EXISTS claimed_project_id;
