-- old-version-safe: Existing member reads use explicit columns and inserts leave the new column NULL. The new table has no application writer.
CREATE TABLE IF NOT EXISTS workspace_custom_role (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    name TEXT NOT NULL,
    capabilities TEXT[] NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, name)
);

ALTER TABLE member ADD COLUMN IF NOT EXISTS custom_role_id UUID;
