CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS dashboard_spec_workspace_page_uidx ON dashboard_spec (workspace_id, page);
