-- Delivery gate facts (RC-308). github_deployment_state holds each
-- repository environment's latest successful deployment; (deployed_at,
-- status_id) orders late deliveries: GitHub's status id only grows, so it
-- breaks ties within one second. github_pull_request.deployments holds, per
-- environment, whether that deployment contains the pull request's merge:
-- {"live": {"sha", "included", "merge_sha", "checked_at"}}. No foreign keys;
-- workspace deletion removes the state rows.
CREATE TABLE IF NOT EXISTS github_deployment_state (
    workspace_id UUID NOT NULL,
    repo_owner   TEXT NOT NULL,
    repo_name    TEXT NOT NULL,
    environment  TEXT NOT NULL,
    sha          TEXT NOT NULL,
    deployed_at  TIMESTAMPTZ NOT NULL,
    status_id    BIGINT NOT NULL,
    PRIMARY KEY (workspace_id, repo_owner, repo_name, environment)
);
ALTER TABLE github_pull_request ADD COLUMN IF NOT EXISTS deployments JSONB NOT NULL DEFAULT '{}'::jsonb;
