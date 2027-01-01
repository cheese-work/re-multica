-- old-version-safe: Creates a standalone receipt table unused by previous servers.
CREATE TABLE pr_ci_review_delay (
    pull_request_id uuid NOT NULL,
    head_sha text NOT NULL,
    PRIMARY KEY (pull_request_id, head_sha)
);
