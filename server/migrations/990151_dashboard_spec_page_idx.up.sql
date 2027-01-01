CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS dashboard_spec_workspace_page_idx ON dashboard_spec (workspace_id, page);
