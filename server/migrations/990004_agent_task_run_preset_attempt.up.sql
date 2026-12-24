-- One frozen run preset snapshot per claim attempt of a reserved task
-- (RC-154). Claim copies the reservation, so a redelivery can never change the
-- tier. The key is the claim generation: a late or duplicate finalize of the
-- same generation writes nothing. Only a task's first attempt reserves its
-- budget (consumes_budget); a redelivery continues it. No foreign keys: workspace teardown deletes
-- rows. Rows are never edited.
CREATE TABLE IF NOT EXISTS agent_task_run_preset_attempt (
    task_id UUID NOT NULL,
    dispatched_at TIMESTAMPTZ NOT NULL,
    workspace_id UUID NOT NULL,
    runtime_id UUID NOT NULL,
    tier TEXT NOT NULL,
    model TEXT NOT NULL,
    effort TEXT NOT NULL,
    servers JSONB NOT NULL,
    limits JSONB NOT NULL,
    launch_digest TEXT NOT NULL,
    policy_revision TEXT NOT NULL,
    preset_revision TEXT NOT NULL,
    consumes_budget BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, dispatched_at)
);

-- A reserved task starts only with the attempt frozen for its current claim.
-- The guard lives in the database so that reserved work never runs on other
-- settings, even if the claim check is reverted before every reservation
-- settles. Unreserved tasks pay one primary-key lookup.
CREATE OR REPLACE FUNCTION agent_task_run_preset_start_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM agent_task_run_preset WHERE task_id = NEW.id)
       AND NOT EXISTS (SELECT 1 FROM agent_task_run_preset_attempt
                       WHERE task_id = NEW.id AND dispatched_at = NEW.dispatched_at) THEN
        RAISE EXCEPTION 'reserved task % has no run preset attempt for this claim', NEW.id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS agent_task_run_preset_start_guard ON agent_task_queue;
CREATE TRIGGER agent_task_run_preset_start_guard
BEFORE UPDATE OF started_at ON agent_task_queue FOR EACH ROW
WHEN (OLD.started_at IS NULL AND NEW.started_at IS NOT NULL)
EXECUTE FUNCTION agent_task_run_preset_start_guard();
