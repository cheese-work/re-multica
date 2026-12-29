ALTER TABLE github_pull_request
    DROP COLUMN IF EXISTS queue_state,
    DROP COLUMN IF EXISTS dequeue_reason,
    DROP COLUMN IF EXISTS review_decision;
