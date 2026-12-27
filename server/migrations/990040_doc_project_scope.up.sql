-- Additive: existing workspace/private documents retain their scope.
ALTER TABLE doc ADD COLUMN IF NOT EXISTS project_id UUID;
ALTER TABLE doc_folder ADD COLUMN IF NOT EXISTS project_id UUID;
