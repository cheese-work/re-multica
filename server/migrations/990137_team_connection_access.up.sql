-- old-version-safe: Older servers ignore this independent member setting.
CREATE TABLE team_connection_access (
    member_id uuid PRIMARY KEY,
    enabled boolean NOT NULL,
    revision bigint NOT NULL
);
