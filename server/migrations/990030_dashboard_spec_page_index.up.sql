CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_dashboard_spec_page ON dashboard_spec (workspace_id, page) WHERE page IS NOT NULL;
