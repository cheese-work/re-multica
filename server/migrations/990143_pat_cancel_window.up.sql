-- old-version-safe: adds an optional field that older writers omit.
SET LOCAL lock_timeout = '2s';

ALTER TABLE personal_access_token ADD COLUMN cancelled_run_times timestamptz[];
