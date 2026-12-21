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
