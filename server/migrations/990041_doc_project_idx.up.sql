-- old-version-safe: The partial index adds no uniqueness or write constraint. e2c7a9ee can read project docs without project-level authorization after rollback.
CREATE INDEX CONCURRENTLY IF NOT EXISTS doc_project_idx ON doc (workspace_id, project_id) WHERE project_id IS NOT NULL;
