-- old-version-safe: The non-unique index adds no write constraint. On rollback, e2c7a9ee can serve doc attachments to non-guest workspace members without checking doc access.
CREATE INDEX CONCURRENTLY IF NOT EXISTS doc_attachment_idx ON attachment (doc_id) WHERE doc_id IS NOT NULL;
