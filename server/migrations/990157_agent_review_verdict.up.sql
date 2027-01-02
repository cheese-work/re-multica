-- old-version-safe: legacy readers and writers retain the original PASS table shape.
CREATE TABLE agent_review_verdict (
    workspace_id UUID NOT NULL,
    pull_request_id UUID NOT NULL,
    reviewed_at TIMESTAMPTZ NOT NULL,
    changes_head_sha TEXT NOT NULL,
    reviewer_provider TEXT NOT NULL,
    reviewer_model TEXT NOT NULL,
    PRIMARY KEY (workspace_id, pull_request_id)
);
