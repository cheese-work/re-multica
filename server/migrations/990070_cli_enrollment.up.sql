-- old-version-safe: Creates only cli_enrollment, which previous servers do not use. Existing tables and rows are untouched.
CREATE TABLE cli_enrollment (
    id UUID NOT NULL DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    host_label TEXT NOT NULL,
    match_code TEXT NOT NULL,
    secret_hash TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'denied')),
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (workspace_id, id)
);
