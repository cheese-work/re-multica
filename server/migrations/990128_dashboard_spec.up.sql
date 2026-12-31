CREATE TABLE dashboard_spec (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    page text,
    source text NOT NULL,
    surface jsonb NOT NULL,
    updated_by uuid NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX dashboard_spec_workspace_page_idx ON dashboard_spec (workspace_id, page);

ALTER TABLE metric_point ADD COLUMN updated_at timestamptz;
