-- old-version-safe: the new table is only used by the host metrics dashboard.
CREATE TABLE IF NOT EXISTS runtime_host_sample (
    workspace_id uuid NOT NULL,
    machine text NOT NULL,
    coarse boolean NOT NULL,
    bucket timestamptz NOT NULL,
    sampled_at timestamptz NOT NULL,
    gauges jsonb NOT NULL,
    PRIMARY KEY (workspace_id, machine, coarse, bucket)
);
