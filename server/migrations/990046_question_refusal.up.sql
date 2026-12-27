-- Refused cards are audit evidence, not comments. Issue/workspace deletion owns retention.
CREATE TABLE question_refusal (
    id uuid NOT NULL,
    workspace_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    agent_id uuid NOT NULL,
    task_id uuid,
    question jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, issue_id, id)
);
