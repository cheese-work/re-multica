-- old-version-safe: adds a receipt table used only by the new push path.
CREATE TABLE github_push_evidence (
    workspace_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    task_id uuid NOT NULL,
    repo text NOT NULL,
    ref text NOT NULL,
    before_sha text NOT NULL,
    head_sha text NOT NULL,
    author_name text NOT NULL,
    author_lab text NOT NULL,
    bot_login text NOT NULL,
    PRIMARY KEY (workspace_id, issue_id, repo, ref, head_sha, task_id, before_sha)
);
