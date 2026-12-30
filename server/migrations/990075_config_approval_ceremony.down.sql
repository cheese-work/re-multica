-- Downgrade before activation or after approval ceremonies have expired and been swept.
ALTER TABLE user_passkey_ceremony
    DROP CONSTRAINT IF EXISTS user_passkey_ceremony_purpose_check,
    ADD CONSTRAINT user_passkey_ceremony_purpose_check
        CHECK (purpose IN ('register', 'verify', 'sign_in', 'direct_sign_in')),
    DROP COLUMN IF EXISTS confirmation_binding;
