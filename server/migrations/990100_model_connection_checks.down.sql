ALTER TABLE model_connection
  DROP COLUMN key_saved_at,
  DROP COLUMN key_saved_by,
  DROP COLUMN enabled_at,
  DROP COLUMN tested_at,
  DROP COLUMN sonnet_check,
  DROP COLUMN opus_check,
  DROP COLUMN tested_credential_digest;
