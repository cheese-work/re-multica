DROP FUNCTION workspace_accepts_new_runs(uuid);
ALTER TABLE workspace DROP COLUMN stop_revision, DROP COLUMN stopped;
