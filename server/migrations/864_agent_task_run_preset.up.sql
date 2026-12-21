-- One run preset reservation per task (RC-153). No claim or launch path reads
-- it yet. No foreign keys: workspace teardown deletes rows. canary_cohort is
-- unique, so a cohort gets at most one Eco canary. Rows are never edited,
-- except that the trigger below stamps scope_changed_at once.
CREATE TABLE IF NOT EXISTS agent_task_run_preset (
    task_id UUID PRIMARY KEY,
    workspace_id UUID NOT NULL,
    agent_id UUID NOT NULL,
    issue_id UUID NOT NULL,
    runtime_id UUID NOT NULL,
    work TEXT NOT NULL CHECK (work IN ('routine', 'standard', 'protected')),
    tier TEXT NOT NULL CHECK (tier IN ('eco', 'balanced', 'deep')),
    reason TEXT NOT NULL,
    policy_revision TEXT NOT NULL,
    preset_revision TEXT NOT NULL,
    model TEXT NOT NULL,
    effort TEXT NOT NULL,
    servers JSONB NOT NULL,
    limits JSONB NOT NULL,
    launch_digest TEXT NOT NULL,
    canary_cohort TEXT UNIQUE CHECK (canary_cohort IS NULL OR tier = 'eco'),
    selected_by UUID NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    scope_changed_at TIMESTAMPTZ
);

-- Any change of the issue's assignee or status, on any write path, lapses its
-- reservations for good: assigning back or reopening needs a new selection.
CREATE OR REPLACE FUNCTION agent_task_run_preset_scope_changed() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE agent_task_run_preset SET scope_changed_at = now()
    WHERE issue_id = NEW.id AND scope_changed_at IS NULL;
    RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS agent_task_run_preset_scope_changed ON issue;
CREATE TRIGGER agent_task_run_preset_scope_changed
AFTER UPDATE OF assignee_type, assignee_id, status ON issue FOR EACH ROW
WHEN (OLD.assignee_type IS DISTINCT FROM NEW.assignee_type OR OLD.assignee_id IS DISTINCT FROM NEW.assignee_id
      OR OLD.status IS DISTINCT FROM NEW.status)
EXECUTE FUNCTION agent_task_run_preset_scope_changed();
