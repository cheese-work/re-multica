SET LOCAL lock_timeout = '2s';
ALTER TABLE channel_task_delivery
    DROP COLUMN approved_at,
    DROP COLUMN approved_by,
    DROP COLUMN review_reason,
    DROP COLUMN review_digest,
    DROP COLUMN review_id;
