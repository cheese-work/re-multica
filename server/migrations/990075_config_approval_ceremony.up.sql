-- old-version-safe: Old writers omit the nullable binding and keep their existing purposes.
ALTER TABLE user_passkey_ceremony
    ADD COLUMN IF NOT EXISTS confirmation_binding TEXT,
    DROP CONSTRAINT IF EXISTS user_passkey_ceremony_purpose_check,
    ADD CONSTRAINT user_passkey_ceremony_purpose_check
        CHECK (purpose IN ('register', 'verify', 'sign_in', 'direct_sign_in', 'config_approval'));
