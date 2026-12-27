-- old-version-safe: adds read-only functions that are unused by previous servers.
-- Run-level evidence is shared by the hourly check, claim fence and fallback.
CREATE FUNCTION runtime_cache_samples(since timestamptz, until_at timestamptz, target uuid)
RETURNS TABLE (task_id uuid, runtime_id uuid, completed_at timestamptz, low_hit boolean)
LANGUAGE sql STABLE AS $$
    SELECT t.id, COALESCE(t.runtime_id, retained.runtime_id), t.completed_at,
           sum(u.cache_read_tokens) * 10 < sum(u.input_tokens + u.cache_read_tokens + u.cache_write_tokens) * 7
    FROM agent_task_queue t
    JOIN task_usage u ON u.task_id = t.id
    LEFT JOIN task_usage_runtime retained ON retained.task_id = t.id
    WHERE t.status = 'completed' AND t.completed_at >= since AND t.completed_at < until_at
      AND (target IS NULL OR COALESCE(t.runtime_id, retained.runtime_id) = target)
    GROUP BY t.id, retained.runtime_id
    HAVING sum(u.input_tokens + u.cache_read_tokens + u.cache_write_tokens) >= 500000
$$;

CREATE FUNCTION runtime_prompt_cache_low(target uuid, at_time timestamptz)
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT count(*) = 3 AND bool_and(recent.low_hit)
    FROM (
        SELECT low_hit FROM runtime_cache_samples(at_time - interval '1 hour', at_time + interval '1 microsecond', target)
        ORDER BY completed_at DESC, task_id DESC LIMIT 3
    ) recent
$$;

CREATE FUNCTION runtime_prompt_cache_held(target uuid, ws uuid, at_time timestamptz)
RETURNS boolean LANGUAGE sql STABLE STRICT AS $$
    SELECT CASE WHEN EXISTS (
        SELECT 1 FROM workspace w JOIN metric_point m ON m.workspace_id = w.id
        WHERE w.id = ws AND w.settings->>'runtime_fallback_enabled' = 'true'
          AND m.metric = 'runtime_cache_observation_start' AND m.scope_type = 'workspace'
          AND m.scope_id = 'workspace' AND m.value <= extract(epoch FROM at_time - interval '48 hours')
    ) THEN runtime_prompt_cache_low(target, at_time) ELSE false END
$$;

CREATE FUNCTION runtime_cache_alarm_seen(target uuid, at_time timestamptz)
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT EXISTS (
        SELECT 1 FROM runtime_cache_samples(at_time - interval '1 hour', at_time, target) s
        WHERE s.low_hit AND runtime_prompt_cache_low(target, s.completed_at)
    )
$$;
