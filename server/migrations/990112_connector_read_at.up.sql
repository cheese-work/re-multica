ALTER TABLE remote_app_connection ADD COLUMN IF NOT EXISTS last_read_at TIMESTAMPTZ;
