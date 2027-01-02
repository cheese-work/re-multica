-- old-version-safe: Adds an independent table used only by newer servers.
CREATE TABLE IF NOT EXISTS agent_commit_receipt (
    workspace_id uuid NOT NULL,
    repo text NOT NULL,
    sha text NOT NULL,
    task_id uuid NOT NULL,
    source_shas text[] NOT NULL DEFAULT ARRAY[]::text[],
    PRIMARY KEY (workspace_id, repo, sha, task_id),
    UNIQUE (task_id, repo, sha)
);
