-- Keep references after content edits so saved versions cannot lose their guard.
CREATE TABLE IF NOT EXISTS doc_attachment (
 doc_id UUID NOT NULL,
 attachment_id UUID NOT NULL,
 workspace_id UUID NOT NULL
);
