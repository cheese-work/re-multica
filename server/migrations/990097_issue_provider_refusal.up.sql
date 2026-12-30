CREATE TABLE issue_provider_refusal (
    issue_id uuid PRIMARY KEY,
    task_id uuid NOT NULL,
    released_at timestamptz
);
