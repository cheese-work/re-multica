-- name: ListMetricPoints :many
SELECT metric, scope_type, scope_id, at, value, source
FROM metric_point
WHERE workspace_id = @workspace_id AND at >= @since AND at <= @until
ORDER BY at, metric, scope_type, scope_id;
