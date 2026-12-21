ALTER TABLE github_pull_request DROP COLUMN IF EXISTS deployments;
DROP TABLE IF EXISTS github_deployment_state;
