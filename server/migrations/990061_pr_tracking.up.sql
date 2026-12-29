ALTER TABLE github_pull_request
    ADD COLUMN IF NOT EXISTS queue_state text,
    ADD COLUMN IF NOT EXISTS dequeue_reason text,
    ADD COLUMN IF NOT EXISTS review_decision text;
