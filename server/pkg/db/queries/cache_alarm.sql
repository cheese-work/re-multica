-- name: RuntimeCacheHeld :one
SELECT runtime_prompt_cache_held(id, workspace_id, COALESCE(sqlc.narg('at_time')::timestamptz, statement_timestamp()))::bool
FROM agent_runtime WHERE id = @id;

-- name: ListRuntimeCacheAlarms :many
SELECT r.id, r.provider, runtime_prompt_cache_held(r.id, r.workspace_id, @at_time::timestamptz)::bool AS held
FROM agent_runtime r
WHERE runtime_cache_alarm_seen(r.id, @at_time::timestamptz);

-- name: StartRuntimeCacheObservation :exec
WITH observation AS (SELECT @at_time::timestamptz AS started_at)
INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source)
SELECT w.id, 'runtime_cache_observation_start', 'workspace', 'workspace',
       (o.started_at AT TIME ZONE 'Asia/Ho_Chi_Minh')::date,
       extract(epoch FROM o.started_at), 'cache-alarm'
FROM workspace w CROSS JOIN observation o
WHERE w.settings->>'runtime_fallback_enabled' = 'true'
  AND NOT EXISTS (SELECT 1 FROM metric_point m WHERE m.workspace_id = w.id
                  AND m.metric = 'runtime_cache_observation_start' AND m.scope_type = 'workspace'
                  AND m.scope_id = 'workspace')
ON CONFLICT DO NOTHING;

-- name: ListRuntimeCacheAlarmCostUsage :many
SELECT r.workspace_id, r.id AS runtime_id, r.provider, COALESCE(u.model, '')::text AS model,
       COALESCE(sum(u.input_tokens), 0)::bigint AS input_tokens, COALESCE(sum(u.output_tokens), 0)::bigint AS output_tokens,
       COALESCE(sum(u.cache_read_tokens), 0)::bigint AS cache_read_tokens, COALESCE(sum(u.cache_write_tokens), 0)::bigint AS cache_write_tokens
FROM runtime_cache_samples(@since::timestamptz, @until_at::timestamptz, NULL::uuid) sample
JOIN agent_runtime r ON r.id = sample.runtime_id
LEFT JOIN task_usage u ON u.task_id = sample.task_id AND sample.low_hit
GROUP BY r.workspace_id, r.id, r.provider, u.model;
