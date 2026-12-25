-- What a merged pull request still needs before acceptance (RC-342): 'none',
-- 'pipeline' or 'live', written by the server from the repository's
-- delivery.toml at the merge. NULL is unknown.
ALTER TABLE github_pull_request ADD COLUMN IF NOT EXISTS delivery_class TEXT;
