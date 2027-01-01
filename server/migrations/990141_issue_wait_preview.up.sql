CREATE TABLE issue_wait_preview (
    workspace_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    reason text NOT NULL,
    episode text NOT NULL,
    PRIMARY KEY (workspace_id, issue_id, reason, episode)
);
