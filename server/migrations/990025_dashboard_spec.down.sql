DROP TRIGGER IF EXISTS metric_point_touch ON metric_point;
DROP FUNCTION IF EXISTS touch_metric_point();
ALTER TABLE metric_point DROP COLUMN IF EXISTS updated_at;
DROP TABLE IF EXISTS dashboard_spec;
