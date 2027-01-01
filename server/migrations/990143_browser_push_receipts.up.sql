-- old-version-safe: Adds an independent table used only by newer push workers.
CREATE TABLE IF NOT EXISTS browser_push_receipt (
    card_id UUID NOT NULL,
    endpoint_digest BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (card_id, endpoint_digest)
);
