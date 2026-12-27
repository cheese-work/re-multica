-- old-version-safe: Adds a non-unique expression index concurrently; existing queries, writes and stored text remain compatible.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_comment_search_fold ON comment USING gin (workspace_id, public.search_fold(lower(content)) gin_trgm_ops) WITH (fastupdate = off);
