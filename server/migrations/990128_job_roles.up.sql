-- old-version-safe: Creates standalone job-role tables unused by previous servers.
CREATE TABLE job_role (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    key text NOT NULL,
    name text NOT NULL,
    UNIQUE (workspace_id, key)
);
CREATE TABLE job_role_holder (
    role_id uuid NOT NULL,
    member_id uuid NOT NULL,
    position integer NOT NULL CHECK (position >= 0),
    source text NOT NULL,
    PRIMARY KEY (role_id, member_id),
    UNIQUE (role_id, position)
);
