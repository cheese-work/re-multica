-- old-version-safe: older servers ignore the new recipient kind, and the new column has an empty default.
SET LOCAL lock_timeout = '2s';
ALTER TABLE user_two_factor ADD COLUMN notified_passkey_addresses text[] NOT NULL DEFAULT '{}';
ALTER TABLE inbox_item DROP CONSTRAINT inbox_item_recipient_type_check,
    ADD CONSTRAINT inbox_item_recipient_type_check
    CHECK ((recipient_type IN ('member', 'agent') AND type <> 'account_security') OR (recipient_type = 'account_security' AND type = 'account_security')) NOT VALID;
