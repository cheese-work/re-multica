-- The issue comments hold the card and answer text. Retain only the lookup
-- metadata here so deleting an answer can still suppress older decisions.
CREATE TABLE IF NOT EXISTS owner_decision (
    workspace_id uuid NOT NULL,
    answer_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    owner_id uuid NOT NULL,
    gate text NOT NULL,
    scope jsonb NOT NULL,
    question_identity text NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    PRIMARY KEY (workspace_id, answer_id)
);
