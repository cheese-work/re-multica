-- Member answers kept for one repository file (RC-678). No answer text is
-- copied: content_md5 pins the source comment as the member wrote it. No
-- foreign keys: workspace deletion cleans up in the application.
CREATE TABLE IF NOT EXISTS confirmed_answer (
    workspace_id uuid NOT NULL,
    scope_repo text NOT NULL,
    scope_path text NOT NULL,
    anchor_blob_sha text NOT NULL,
    source_comment_id uuid NOT NULL,
    content_md5 text NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, source_comment_id)
);
