ALTER TABLE user_two_factor DROP COLUMN notified_passkey_addresses;
-- Hide existing security notices under old readers. They can still be deleted.
ALTER TABLE inbox_item DROP CONSTRAINT inbox_item_recipient_type_check,
    ADD CONSTRAINT inbox_item_recipient_type_check CHECK (recipient_type IN ('member', 'agent')) NOT VALID;
