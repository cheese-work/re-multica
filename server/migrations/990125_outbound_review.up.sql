-- old-version-safe: nullable review fields are unused by older subscribers.
SET LOCAL lock_timeout = '2s';
ALTER TABLE channel_task_delivery
    ADD COLUMN review_id uuid,
    ADD COLUMN review_digest bytea,
    ADD COLUMN review_reason text,
    ADD COLUMN approved_by uuid,
    ADD COLUMN approved_at timestamptz;
