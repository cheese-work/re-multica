CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_comment_search_fold ON comment USING gin (public.search_fold(lower(content)) gin_trgm_ops) WITH (fastupdate = off);
