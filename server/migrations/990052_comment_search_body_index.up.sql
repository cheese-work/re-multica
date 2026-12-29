-- old-version-safe: Concurrently indexes the derived table after the migrator backfills it in independently committed batches. Both versions can continue writing comments.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_comment_search_body_fold ON comment_search_body USING gin (workspace_id, folded_content gin_trgm_ops) WITH (fastupdate = off);
