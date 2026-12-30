DROP TRIGGER snapshot_agent_task_room ON agent_task_queue;
DROP FUNCTION snapshot_agent_task_room();
ALTER TABLE agent_task_queue
    DROP COLUMN run_project_resolved,
    DROP COLUMN first_human_id,
    DROP COLUMN run_project_id;
