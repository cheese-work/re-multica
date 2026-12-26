DROP TRIGGER IF EXISTS guard_workspace_setup_execution ON chat_wakeup;
DROP TRIGGER IF EXISTS guard_workspace_setup_execution ON issue_wakeup_receipt;
DROP TRIGGER IF EXISTS guard_workspace_setup_execution ON webhook_delivery;
DROP TRIGGER IF EXISTS guard_workspace_setup_execution ON autopilot_run;
DROP TRIGGER IF EXISTS guard_workspace_setup_execution ON task_token;
DROP TRIGGER IF EXISTS guard_workspace_setup_execution ON agent_task_queue;
DROP FUNCTION IF EXISTS guard_workspace_setup_execution();
DROP FUNCTION IF EXISTS assert_workspace_execution_ready(uuid[]);
ALTER TABLE workspace_setup DROP COLUMN IF EXISTS ready_at;
