-- One write-once run preset reservation per task (RC-153). No claim or launch
-- path reads it yet. No foreign keys: workspace teardown deletes rows.
-- canary_cohort is unique, so a cohort gets at most one Eco canary.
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
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
