-- The latest independent agent-review PASS for each linked pull request, and the
-- exact head, base and labels it covered (no FKs; app-managed cleanup).
CREATE TABLE IF NOT EXISTS agent_review_pass (
    workspace_id UUID NOT NULL,
    pull_request_id UUID NOT NULL,
    issue_id UUID NOT NULL,
    task_id UUID NOT NULL,
    reviewer_agent_id UUID NOT NULL,
    reviewer_lab TEXT NOT NULL,
    head_sha TEXT NOT NULL,
    base_sha TEXT NOT NULL,
    labels TEXT[] NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, pull_request_id)
);
