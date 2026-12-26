DELETE FROM pinned_item WHERE item_type = 'dashboard';
ALTER TABLE pinned_item DROP CONSTRAINT IF EXISTS pinned_item_item_type_check;
ALTER TABLE pinned_item ADD CONSTRAINT pinned_item_item_type_check
    CHECK (item_type IN ('issue', 'project', 'view'));
DROP TRIGGER IF EXISTS metric_point_touch ON metric_point;
DROP FUNCTION IF EXISTS touch_metric_point();
ALTER TABLE metric_point DROP COLUMN IF EXISTS updated_at;
DROP TABLE IF EXISTS dashboard_page;
