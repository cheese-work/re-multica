ALTER TABLE comment_code_verification
    DROP COLUMN requested_at,
    DROP COLUMN requested_revision,
    DROP COLUMN requester_id;
