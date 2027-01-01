-- Keep the lookup namespace after the source issue is deleted.
ALTER TABLE owner_decision ADD COLUMN IF NOT EXISTS project_id uuid;

UPDATE owner_decision d SET project_id = i.project_id
FROM issue i
WHERE d.project_id IS NULL AND i.id = d.issue_id AND i.workspace_id = d.workspace_id;
