-- Agent-written dashboard specs (RC-661). source is the A2UI Express the agent
-- wrote, surface the A2UI JSON compiled from it. A spec has its own id; page
-- names the page that shows it ('workspace'), NULL for none. No foreign keys:
-- workspace deletion cleans up in the application.
CREATE TABLE IF NOT EXISTS dashboard_spec (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    page text,
    source text NOT NULL,
    surface jsonb NOT NULL,
    updated_by uuid NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- When a metric value was written, so a card can show its age. Rows from before
-- this column stay NULL. A trigger covers every writer on update.
ALTER TABLE metric_point ADD COLUMN IF NOT EXISTS updated_at timestamptz;
ALTER TABLE metric_point ALTER COLUMN updated_at SET DEFAULT now();
CREATE OR REPLACE FUNCTION touch_metric_point() RETURNS trigger AS $$
BEGIN
    NEW.updated_at := now();
    RETURN NEW;
END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS metric_point_touch ON metric_point;
CREATE TRIGGER metric_point_touch BEFORE UPDATE ON metric_point
    FOR EACH ROW EXECUTE FUNCTION touch_metric_point();
