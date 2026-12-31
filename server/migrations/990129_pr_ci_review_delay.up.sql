-- old-version-safe: Creates a standalone receipt table unused by previous servers.
CREATE TABLE pr_ci_review_delay (
    pull_request_id uuid NOT NULL REFERENCES github_pull_request(id) ON DELETE CASCADE,
    head_sha text NOT NULL,
    PRIMARY KEY (pull_request_id, head_sha)
);
