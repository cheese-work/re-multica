CREATE TABLE dashboard_spec (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    page text,
    source text NOT NULL,
    surface jsonb NOT NULL,
    updated_by uuid NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, page)
);

ALTER TABLE metric_point ADD COLUMN updated_at timestamptz;
ALTER TABLE metric_point ALTER COLUMN updated_at SET DEFAULT now();
CREATE FUNCTION touch_metric_point() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at := now();
    RETURN NEW;
END;
$$;
CREATE TRIGGER metric_point_touch BEFORE UPDATE ON metric_point
    FOR EACH ROW EXECUTE FUNCTION touch_metric_point();
