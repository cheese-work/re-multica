-- old-version-safe: Adds nullable request columns and an optional task context reference. Prior writers still insert and read the same verdict fields.
ALTER TABLE comment_code_verification
    ADD COLUMN requested_at timestamptz,
    ADD COLUMN requested_revision bigint,
    ADD COLUMN requester_id uuid;

UPDATE agent_task_queue t
SET context = t.context || jsonb_build_object('code_verification_comment_id', v.comment_id)
FROM comment_code_verification v
WHERE v.task_id = t.id AND t.context->>'code_verification' = 'true';
