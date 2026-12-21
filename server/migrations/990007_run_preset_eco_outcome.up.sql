-- Trusted Eco outcomes (RC-284), recorded by a workspace owner or admin once
-- per cohort, issue (the logical task) and kind. No foreign keys: workspace
-- teardown deletes rows. Rows are never edited.
CREATE TABLE IF NOT EXISTS agent_task_run_preset_outcome (
    cohort TEXT NOT NULL,
    issue_id UUID NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('decision', 'accepted', 'quality_reopen')),
    first_pass BOOLEAN NOT NULL DEFAULT false CHECK (NOT first_pass OR kind = 'decision'),
    task_id UUID NOT NULL,
    workspace_id UUID NOT NULL,
    recorded_by UUID NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (cohort, issue_id, kind)
);

-- A cohort's Eco stop holds until an authorized reset stamps it and then stays
-- as history; outcomes up to stopped_at show why. One active stop (990008).
CREATE TABLE IF NOT EXISTS run_preset_eco_stop (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    cohort TEXT NOT NULL,
    workspace_id UUID NOT NULL,
    reason TEXT NOT NULL,
    stopped_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    reset_by UUID,
    reset_at TIMESTAMPTZ,
    CHECK ((reset_by IS NULL) = (reset_at IS NULL))
);
