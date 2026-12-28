-- old-version-safe: Legacy attachment inserts leave doc_id NULL and pass the check. On rollback, e2c7a9ee lacks doc-level download checks and may try to rebind doc attachments, which the constraint rejects.
ALTER TABLE attachment ADD COLUMN IF NOT EXISTS doc_id UUID;
ALTER TABLE attachment ADD CONSTRAINT attachment_doc_owner CHECK (doc_id IS NULL OR (issue_id IS NULL AND comment_id IS NULL AND chat_session_id IS NULL AND chat_message_id IS NULL AND task_id IS NULL AND source_context_id IS NULL)) NOT VALID;
