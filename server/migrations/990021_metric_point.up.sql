-- Daily delivery metrics (RC-663): one row per workspace, metric, scope and ICT
-- day. scripts/metrics writes it; NULL value means "no data", never 0. No
-- foreign keys: workspace deletion cleans up in the application.
CREATE TABLE IF NOT EXISTS metric_point (
    workspace_id uuid NOT NULL,
    metric text NOT NULL,
    scope_type text NOT NULL,
    scope_id text NOT NULL,
    at date NOT NULL,
    value double precision,
    source text NOT NULL,
    PRIMARY KEY (workspace_id, metric, scope_type, scope_id, at)
);
