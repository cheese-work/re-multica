-- Burn governor decisions (RC-659): one row per workspace and 15 minute tick.
-- The newest row is the level run admission applies. No foreign keys: workspace
-- deletion cleans up in the application.
CREATE TABLE IF NOT EXISTS burn_decision (
    workspace_id uuid NOT NULL,
    at timestamptz NOT NULL,
    pace double precision,
    steps int NOT NULL,
    urgent_only boolean NOT NULL,
    enforced boolean NOT NULL,
    detail jsonb NOT NULL,
    PRIMARY KEY (workspace_id, at)
);
