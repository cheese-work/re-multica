CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS doc_attachment_idx ON doc_attachment (attachment_id, doc_id);
