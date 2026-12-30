-- old-version-safe: existing PR inserts use the empty base default.
SET LOCAL lock_timeout = '2s';
ALTER TABLE github_pull_request ADD COLUMN base_ref text NOT NULL DEFAULT '';
ALTER TABLE issue ADD COLUMN pr_milestone jsonb;
