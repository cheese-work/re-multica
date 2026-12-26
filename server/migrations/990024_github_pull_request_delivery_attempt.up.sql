-- When the server last tried to set delivery_class (RC-342), so that the
-- deployment sweep retries an unclassified merge at most hourly. NULL is never
-- tried.
ALTER TABLE github_pull_request ADD COLUMN IF NOT EXISTS delivery_class_attempted_at TIMESTAMPTZ;
