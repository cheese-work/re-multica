CREATE TABLE dashboard_spec (
    id uuid DEFAULT gen_random_uuid() PRIMARY KEY,
    workspace_id uuid NOT NULL,
    page text NOT NULL,
    source text NOT NULL,
    surface jsonb NOT NULL,
    updated_by uuid NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, page)
);

ALTER TABLE metric_point ADD COLUMN updated_at timestamptz;
