-- Deployments that contain a merged pull request, keyed by environment:
-- {"live": {"sha": deployed commit, "merge_sha": merge commit, "at": time}}.
-- A "deployed" wakeup condition reads it (RC-308).
ALTER TABLE github_pull_request ADD COLUMN IF NOT EXISTS deployments JSONB NOT NULL DEFAULT '{}'::jsonb;
