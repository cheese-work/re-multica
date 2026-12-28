CREATE INDEX CONCURRENTLY IF NOT EXISTS doc_attachment_idx ON attachment (doc_id) WHERE doc_id IS NOT NULL;
