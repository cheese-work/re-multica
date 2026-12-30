-- old-version-safe: nullable provenance is only written by the new comment editor
ALTER TABLE comment ADD COLUMN IF NOT EXISTS posting_task_id uuid;
