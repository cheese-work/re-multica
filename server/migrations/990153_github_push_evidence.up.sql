-- old-version-safe: adds a receipt table used only by the new push path.
CREATE TABLE github_push_evidence (
    task_id uuid NOT NULL REFERENCES agent_task_queue(id) ON DELETE CASCADE,
    repo text NOT NULL,
    ref text NOT NULL,
    before_sha text NOT NULL,
    head_sha text NOT NULL,
    author_name text NOT NULL,
    author_lab text NOT NULL,
    bot_login text NOT NULL,
    PRIMARY KEY (task_id, repo, ref, head_sha, before_sha)
);

CREATE INDEX github_push_evidence_ref_idx ON github_push_evidence (repo, ref, head_sha);
