-- Readiness is independent of the slug lease and onboarding feature flag.
-- Only a later activation transaction may set this; setup HTTP inputs cannot.
ALTER TABLE workspace_setup ADD COLUMN ready_at timestamptz;

-- One server-ledger guard shared by durable execution boundaries and outbound hooks.
CREATE OR REPLACE FUNCTION workspace_execution_ready(workspaces uuid[]) RETURNS boolean
LANGUAGE sql AS $$
 SELECT NOT EXISTS (SELECT 1 FROM workspace_setup WHERE target_id = ANY(workspaces) AND ready_at IS NULL);
$$;

CREATE OR REPLACE FUNCTION assert_workspace_execution_ready(workspaces uuid[]) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
 IF NOT workspace_execution_ready(workspaces) THEN
  RAISE EXCEPTION 'workspace setup is not ready' USING ERRCODE = '55000', CONSTRAINT = 'workspace_setup_not_ready';
 END IF;
END;
$$;

CREATE OR REPLACE FUNCTION guard_workspace_setup_execution() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE workspaces uuid[];
BEGIN
 CASE TG_TABLE_NAME
 WHEN 'agent_task_queue' THEN
  -- Terminal cleanup stays available, but no active insert/update can bypass
  -- the guard (including claims, recovery, reruns and running-task supplements).
  IF NEW.status IN ('completed','failed','cancelled') THEN RETURN NEW; END IF;
  SELECT array_agg(workspace_id) INTO workspaces FROM (
   SELECT workspace_id FROM agent WHERE id=NEW.agent_id
   UNION SELECT workspace_id FROM issue WHERE id=NEW.issue_id
   UNION SELECT workspace_id FROM agent_runtime WHERE id=NEW.runtime_id
  ) owners;
 WHEN 'task_token' THEN
  -- Last delivery gate, including a claim prepared before quarantine was visible.
  SELECT array_agg(workspace_id) INTO workspaces FROM (
   SELECT NEW.workspace_id AS workspace_id
   UNION SELECT a.workspace_id FROM agent a WHERE a.id=NEW.agent_id
   UNION SELECT a.workspace_id FROM agent_task_queue t JOIN agent a ON a.id=t.agent_id WHERE t.id=NEW.task_id
  ) owners;
 WHEN 'autopilot_run' THEN
  IF NEW.status IN ('completed','failed','skipped') THEN RETURN NEW; END IF;
  SELECT ARRAY[workspace_id] INTO workspaces FROM autopilot WHERE id=NEW.autopilot_id;
 WHEN 'webhook_delivery' THEN
  IF NEW.status NOT IN ('queued','dispatched') THEN RETURN NEW; END IF;
  SELECT ARRAY[NEW.workspace_id,workspace_id] INTO workspaces FROM autopilot WHERE id=NEW.autopilot_id;
 WHEN 'issue_wakeup_receipt' THEN
  SELECT ARRAY[workspace_id] INTO workspaces FROM issue_wakeup WHERE id=NEW.wakeup_id;
  -- Capture runs inside the human write's trigger. Drop its hint without
  -- aborting the write. Direct receipt writes still reach the assertion.
  IF TG_OP='INSERT' AND pg_trigger_depth()>1 AND NOT workspace_execution_ready(workspaces) THEN RETURN NULL; END IF;
 WHEN 'chat_wakeup' THEN
  IF NEW.last_fired_at IS NOT DISTINCT FROM OLD.last_fired_at THEN RETURN NEW; END IF;
  workspaces := ARRAY[NEW.workspace_id];
 END CASE;
 PERFORM assert_workspace_execution_ready(workspaces);
 RETURN NEW;
END;
$$;

CREATE TRIGGER guard_workspace_setup_execution BEFORE INSERT OR UPDATE ON agent_task_queue
 FOR EACH ROW EXECUTE FUNCTION guard_workspace_setup_execution();
CREATE TRIGGER guard_workspace_setup_execution BEFORE INSERT OR UPDATE ON task_token
 FOR EACH ROW EXECUTE FUNCTION guard_workspace_setup_execution();
CREATE TRIGGER guard_workspace_setup_execution BEFORE INSERT OR UPDATE ON autopilot_run
 FOR EACH ROW EXECUTE FUNCTION guard_workspace_setup_execution();
CREATE TRIGGER guard_workspace_setup_execution BEFORE INSERT OR UPDATE ON webhook_delivery
 FOR EACH ROW EXECUTE FUNCTION guard_workspace_setup_execution();
CREATE TRIGGER guard_workspace_setup_execution BEFORE INSERT OR UPDATE ON issue_wakeup_receipt
 FOR EACH ROW EXECUTE FUNCTION guard_workspace_setup_execution();
CREATE TRIGGER guard_workspace_setup_execution BEFORE UPDATE ON chat_wakeup
 FOR EACH ROW EXECUTE FUNCTION guard_workspace_setup_execution();
