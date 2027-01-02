-- old-version-safe: existing queries name their columns, and old inserts use the empty default.
ALTER TABLE agent_review_pass ADD COLUMN base_ref TEXT NOT NULL DEFAULT '';
