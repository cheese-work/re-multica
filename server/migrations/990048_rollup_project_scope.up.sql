-- old-version-safe: adds read-only functions that are unused by previous servers.
CREATE FUNCTION rollup_project_visible(project_id uuid, hidden uuid[])
RETURNS boolean LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT hidden IS NULL
        OR NOT (COALESCE(project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(hidden))
$$;

CREATE FUNCTION rollup_chat_visible(target_session_id uuid, hidden uuid[])
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT hidden IS NULL OR target_session_id IS NULL OR EXISTS (
        SELECT 1 FROM chat_session cs WHERE cs.id = target_session_id
          AND rollup_project_visible(CASE WHEN cs.is_project_main THEN cs.project_id END, hidden)
    )
$$;

-- Project sources follow projectaccess.TaskProjects, plus the project of a project chat.
CREATE FUNCTION rollup_task_visible(task agent_task_queue, hidden uuid[])
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN hidden IS NULL THEN true ELSE
        (task.doc_id IS NULL OR EXISTS (
            SELECT 1 FROM doc d WHERE d.id = task.doc_id AND rollup_project_visible(d.project_id, hidden)
        )) AND CASE
            WHEN task.issue_id IS NOT NULL THEN EXISTS (
                SELECT 1 FROM issue i WHERE i.id = task.issue_id AND rollup_project_visible(i.project_id, hidden)
            )
            WHEN task.chat_session_id IS NOT NULL THEN rollup_chat_visible(task.chat_session_id, hidden)
            WHEN task.autopilot_run_id IS NOT NULL THEN EXISTS (
                SELECT 1 FROM autopilot_run r
                JOIN autopilot a ON a.id = r.autopilot_id
                WHERE r.id = task.autopilot_run_id AND rollup_project_visible(a.project_id, hidden)
            )
            WHEN task.context->>'type' = 'quick_create' THEN (
                SELECT (refs.project_id IS NULL OR rollup_project_visible(refs.project_id, hidden))
                   AND (parent.project_id IS NULL OR rollup_project_visible(parent.project_id, hidden))
                   AND (refs.project_id IS NOT NULL OR parent.project_id IS NOT NULL
                        OR rollup_project_visible(NULL, hidden))
                FROM (SELECT
                    CASE WHEN pg_input_is_valid(task.context->>'project_id', 'uuid')
                        THEN (task.context->>'project_id')::uuid END AS project_id,
                    CASE WHEN pg_input_is_valid(task.context->>'parent_issue_id', 'uuid')
                        THEN (task.context->>'parent_issue_id')::uuid END AS parent_issue_id
                ) refs
                LEFT JOIN issue parent ON parent.id = refs.parent_issue_id
            )
            ELSE rollup_project_visible(NULL, hidden)
        END
    END
$$;

CREATE VIEW rollup_usage_bucket AS
SELECT bucket_hour, workspace_id, runtime_id, agent_id, project_id, squad_id, provider, model,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd_ticks,
    uncosted_input_tokens, uncosted_output_tokens, uncosted_cache_read_tokens,
    uncosted_cache_write_tokens, task_count
FROM task_usage_hourly;

-- The cached hourly rows carry the issue project at aggregation time. Use
-- current task sources for a scoped read, including runs with no issue.
CREATE FUNCTION rollup_usage_hourly(
    scope_workspace uuid, scope_runtime uuid, since_at timestamptz, hidden uuid[]
) RETURNS SETOF rollup_usage_bucket LANGUAGE sql STABLE AS $$
    SELECT u.* FROM rollup_usage_bucket u
    WHERE hidden IS NULL AND u.bucket_hour >= since_at
      AND (scope_runtime IS NULL OR u.runtime_id = scope_runtime)
      AND (scope_workspace IS NULL OR u.workspace_id = scope_workspace)
    UNION ALL
    SELECT task_usage_hour_bucket(tu.created_at), a.workspace_id,
        COALESCE(t.runtime_id, ur.runtime_id), t.agent_id, i.project_id,
        COALESCE(t.usage_squad_id, t.squad_id), tu.provider, tu.model,
        SUM(tu.input_tokens), SUM(tu.output_tokens), SUM(tu.cache_read_tokens), SUM(tu.cache_write_tokens),
        COALESCE(SUM(tu.cost_usd_ticks), 0)::bigint,
        COALESCE(SUM(tu.input_tokens) FILTER (WHERE tu.cost_usd_ticks IS NULL), 0),
        COALESCE(SUM(tu.output_tokens) FILTER (WHERE tu.cost_usd_ticks IS NULL), 0),
        COALESCE(SUM(tu.cache_read_tokens) FILTER (WHERE tu.cost_usd_ticks IS NULL), 0),
        COALESCE(SUM(tu.cache_write_tokens) FILTER (WHERE tu.cost_usd_ticks IS NULL), 0),
        COUNT(DISTINCT tu.task_id)
    FROM task_usage tu
    JOIN agent_task_queue t ON t.id = tu.task_id
    JOIN agent a ON a.id = t.agent_id
    LEFT JOIN issue i ON i.id = t.issue_id
    LEFT JOIN task_usage_runtime ur ON ur.task_id = t.id
    WHERE hidden IS NOT NULL AND tu.created_at >= since_at
      AND task_usage_hour_bucket(tu.created_at) >= since_at
      AND (scope_runtime IS NULL OR COALESCE(t.runtime_id, ur.runtime_id) = scope_runtime)
      AND (scope_workspace IS NULL OR a.workspace_id = scope_workspace)
      AND COALESCE(t.runtime_id, ur.runtime_id) IS NOT NULL
      AND CASE WHEN t.issue_id IS NOT NULL AND t.doc_id IS NULL
          THEN i.id IS NOT NULL AND rollup_project_visible(i.project_id, hidden)
          ELSE rollup_task_visible(t, hidden)
      END
    GROUP BY 1, 2, 3, 4, 5, 6, 7, 8
$$;
