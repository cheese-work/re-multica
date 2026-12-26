-- The daily prompt-cache alarm (RC-703). A day is the ICT day metric_point
-- uses. Callers pass its bounds as timestamps.

-- name: ListCacheAlarmUsage :many
SELECT h.workspace_id, h.agent_id, a.name AS agent_name, a.owner_id,
       sum(h.cache_read_tokens)::bigint AS cached_tokens,
       sum(h.input_tokens + h.cache_read_tokens + h.cache_write_tokens)::bigint AS input_tokens
FROM task_usage_hourly h
JOIN agent a ON a.id = h.agent_id AND a.workspace_id = h.workspace_id AND a.archived_at IS NULL
WHERE h.bucket_hour >= @since::timestamptz AND h.bucket_hour < @until::timestamptz
GROUP BY h.workspace_id, h.agent_id, a.name, a.owner_id
HAVING sum(h.input_tokens + h.cache_read_tokens + h.cache_write_tokens) >= @min_tokens::bigint;

-- name: CacheAlarmDropIsOpen :one
-- True while the last alarm has had no healthy day after it, so the
-- same drop is not reported again.
SELECT EXISTS (
    SELECT 1
    FROM (
        SELECT max(m.at) AS at FROM metric_point m
        WHERE m.workspace_id = @workspace_id AND m.metric = @metric
          AND m.scope_type = 'agent' AND m.scope_id = CAST(@agent_id::uuid AS text)
    ) last_alarm
    WHERE last_alarm.at IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM task_usage_hourly h
        WHERE h.workspace_id = @workspace_id AND h.agent_id = @agent_id::uuid
          AND h.bucket_hour >= ((last_alarm.at + 1)::timestamp AT TIME ZONE 'Asia/Ho_Chi_Minh')
          AND h.bucket_hour < @until::timestamptz
        GROUP BY (h.bucket_hour AT TIME ZONE 'Asia/Ho_Chi_Minh')::date
        HAVING sum(h.input_tokens + h.cache_read_tokens + h.cache_write_tokens) >= @min_tokens::bigint
           AND sum(h.cache_read_tokens) * 100 >= sum(h.input_tokens + h.cache_read_tokens + h.cache_write_tokens) * @min_percent::bigint
    )
);

-- name: ListCacheAlarmRecipients :many
-- The agent owner, or the workspace owners and admins when that person is not a member.
SELECT m.user_id FROM member m
WHERE m.workspace_id = @workspace_id AND (
    m.user_id = @agent_owner_id::uuid
    OR (m.role IN ('owner', 'admin') AND NOT EXISTS (
        SELECT 1 FROM member o
        WHERE o.workspace_id = @workspace_id AND o.user_id = @agent_owner_id::uuid
    ))
);
