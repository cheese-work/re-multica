CREATE TABLE pilot_claim_receipt (
    task_id uuid PRIMARY KEY REFERENCES agent_task_queue(id) ON DELETE CASCADE,
    token_id uuid NOT NULL REFERENCES task_token(id) ON DELETE CASCADE,
    dispatched_at timestamptz NOT NULL,
    attachment_ids uuid[] NOT NULL
);
