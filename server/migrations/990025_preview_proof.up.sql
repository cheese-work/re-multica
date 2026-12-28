-- A record that someone operated a preview of a linked pull request at one head
-- (RC-342). Append-only; no foreign keys: issue and workspace deletion clean up
-- in the application.
CREATE TABLE IF NOT EXISTS preview_proof (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    pull_request_id uuid NOT NULL,
    pull_request_url text NOT NULL,
    head_sha text NOT NULL,
    preview_url text NOT NULL,
    steps jsonb NOT NULL,
    attachment_ids uuid[] NOT NULL,
    writer_type text NOT NULL,
    writer_id uuid NOT NULL,
    task_id uuid,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
