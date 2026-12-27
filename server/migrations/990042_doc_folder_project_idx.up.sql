CREATE INDEX CONCURRENTLY IF NOT EXISTS doc_folder_project_idx ON doc_folder (workspace_id, project_id) WHERE project_id IS NOT NULL;
