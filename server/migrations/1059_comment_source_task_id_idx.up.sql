-- old-version-safe: A non-unique partial index on existing comment.source_task_id preserves e2c7a9ee reads and writes.
-- MUL-12401: index the unread run lookup. Few comments share a run, so created_at stays out of the key.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_comment_source_task_id
    ON comment (source_task_id)
    WHERE source_task_id IS NOT NULL;
