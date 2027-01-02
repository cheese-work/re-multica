SET LOCAL lock_timeout = '2s';

DROP TRIGGER guard_pat_run_cancellation ON agent_task_queue;
DROP FUNCTION guard_pat_run_cancellation();
ALTER TABLE personal_access_token DROP COLUMN cancelled_run_times;
