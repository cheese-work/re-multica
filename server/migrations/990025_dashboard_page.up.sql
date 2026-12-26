-- Agent-written dashboard page (RC-661): one per workspace. source is the A2UI
-- Express the agent wrote, surface the A2UI JSON compiled from it. No foreign
-- keys: workspace deletion cleans up in the application.
CREATE TABLE IF NOT EXISTS dashboard_page (
    workspace_id uuid PRIMARY KEY,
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

ALTER TABLE pinned_item DROP CONSTRAINT IF EXISTS pinned_item_item_type_check;
ALTER TABLE pinned_item ADD CONSTRAINT pinned_item_item_type_check
    CHECK (item_type IN ('issue', 'project', 'view', 'dashboard'));
