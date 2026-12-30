ALTER TABLE model_connection
  ADD COLUMN key_saved_at timestamptz,
  ADD COLUMN key_saved_by uuid,
  ADD COLUMN enabled_at timestamptz,
  ADD COLUMN tested_at timestamptz,
  ADD COLUMN sonnet_check text,
  ADD COLUMN opus_check text,
  ADD COLUMN tested_credential_digest bytea;
