CREATE INDEX CONCURRENTLY IF NOT EXISTS doc_project_idx ON doc (workspace_id, project_id) WHERE project_id IS NOT NULL;
