-- old-version-safe: existing servers leave the new column at its default.
ALTER TABLE personal_access_token ADD COLUMN workspace_limit_undoable boolean NOT NULL DEFAULT false;
