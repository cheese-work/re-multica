-- old-version-safe: Adds nullable receipt fields. Older token writers use named columns and older readers keep their existing projection.
ALTER TABLE task_token
    ADD COLUMN pilot_dispatched_at timestamptz,
    ADD COLUMN pilot_attachment_ids uuid[];
