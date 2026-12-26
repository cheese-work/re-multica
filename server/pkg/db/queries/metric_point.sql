-- name: ListMetricPoints :many
SELECT metric, scope_type, scope_id, at, value, source, updated_at
FROM metric_point
WHERE workspace_id = @workspace_id AND at >= @since AND at <= @until
  -- Per-agent rows are job state (RC-703); the endpoint has no agent visibility check.
  AND scope_type <> 'agent'
ORDER BY at, metric, scope_type, scope_id;

-- name: UpsertMetricPoint :exec
INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source)
VALUES (@workspace_id, @metric, @scope_type, @scope_id, @at, @value, @source)
ON CONFLICT (workspace_id, metric, scope_type, scope_id, at) DO UPDATE
SET value = EXCLUDED.value, source = EXCLUDED.source;

-- name: ClearMetricPoints :exec
UPDATE metric_point SET value = NULL
WHERE workspace_id = @workspace_id AND source = @source AND at = @at;
