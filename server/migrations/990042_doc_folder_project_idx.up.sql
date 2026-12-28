-- old-version-safe: The partial index adds no uniqueness or write constraint. e2c7a9ee does not enforce project-scoped doc or folder access after rollback.
CREATE INDEX CONCURRENTLY IF NOT EXISTS doc_folder_project_idx ON doc_folder (workspace_id, project_id) WHERE project_id IS NOT NULL;
