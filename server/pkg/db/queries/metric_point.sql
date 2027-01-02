-- name: ListMetricPoints :many
SELECT metric, scope_type, scope_id, at, value, source, updated_at
FROM metric_point
WHERE workspace_id = @workspace_id AND at >= @since AND at <= @until
  -- Per-agent rows are job state (RC-703); the endpoint has no agent visibility check.
  AND scope_type <> 'agent' AND metric <> 'runtime_cache_observation_start'
  -- Members read delivery totals only; any other scope is owner/admin until listed here (RC-660).
  AND (@all_scopes::bool OR scope_type = 'maker')
ORDER BY at, metric, scope_type, scope_id;

-- name: UpsertMetricPoint :exec
INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source, updated_at)
VALUES (@workspace_id, @metric, @scope_type, @scope_id, @at, @value, @source, statement_timestamp())
ON CONFLICT (workspace_id, metric, scope_type, scope_id, at) DO UPDATE
SET value = EXCLUDED.value, source = EXCLUDED.source, updated_at = EXCLUDED.updated_at;

-- name: ClearMetricPoints :exec
UPDATE metric_point SET value = NULL, updated_at = statement_timestamp()
WHERE workspace_id = @workspace_id AND source = @source AND at = @at;
