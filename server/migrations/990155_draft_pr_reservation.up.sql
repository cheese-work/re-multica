-- old-version-safe: adds an independent table.
CREATE TABLE draft_pr_reservation (
    id uuid PRIMARY KEY,
    workspace_id uuid NOT NULL,
    project_id uuid NOT NULL,
    task_id uuid NOT NULL,
    repo text NOT NULL,
    head_ref text NOT NULL,
    base_ref text NOT NULL,
    pr_number integer CHECK (pr_number > 0),
    UNIQUE (workspace_id, project_id, repo, head_ref, base_ref)
);
