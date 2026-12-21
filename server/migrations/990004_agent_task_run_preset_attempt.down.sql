-- Claim receipts are an audit trail, and the start guard fences reserved work
-- until it settles, so this refuses while either still matters.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM agent_task_run_preset_attempt) THEN
        RAISE EXCEPTION 'cannot roll back run preset attempts while claim receipts exist';
    END IF;
    IF EXISTS (
        SELECT 1 FROM agent_task_run_preset p
        JOIN agent_task_queue q ON q.id = p.task_id
        WHERE q.status IN ('queued', 'dispatched', 'waiting_local_directory', 'deferred')
    ) THEN
        RAISE EXCEPTION 'cannot roll back run preset attempts while reserved tasks are pending';
    END IF;
END $$;

DROP TRIGGER IF EXISTS agent_task_run_preset_start_guard ON agent_task_queue;
DROP FUNCTION IF EXISTS agent_task_run_preset_start_guard();
DROP TABLE IF EXISTS agent_task_run_preset_attempt;
