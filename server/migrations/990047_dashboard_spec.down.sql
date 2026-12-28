DROP TRIGGER metric_point_touch ON metric_point;
DROP FUNCTION touch_metric_point();
ALTER TABLE metric_point DROP COLUMN updated_at;
DROP TABLE dashboard_spec;
