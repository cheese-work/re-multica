-- old-version-safe: older servers leave the new column at its empty default.
SET LOCAL lock_timeout = '2s';
ALTER TABLE user_two_factor ADD COLUMN notified_passkey_addresses text[] NOT NULL DEFAULT '{}';
