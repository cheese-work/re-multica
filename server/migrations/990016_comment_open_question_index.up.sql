CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_comment_open_question ON comment (workspace_id) WHERE question IS NOT NULL AND question_answered_at IS NULL AND deleted_at IS NULL;
