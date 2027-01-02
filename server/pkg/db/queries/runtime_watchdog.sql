-- name: ListRuntimeStalls :many
-- Open only when an overdue run could start and the agent is idle.
-- Keep the incident open while any eligible run is overdue.
WITH queue_candidates AS (
    SELECT a.workspace_id, a.id AS agent_id, t.runtime_id, t.created_at,
           -- Retry timing affects opening, but never closes an incident.
           (t.not_before IS NULL OR t.not_before <= sqlc.arg('as_of')::timestamptz
           OR (i.status = 'agent_review' AND t.context->'review_ci_delayed' = 'true'::jsonb)
           OR (jsonb_typeof(t.context->'claim_source_failures') = 'number'
               AND t.context->'claim_source_failures' > '0'::jsonb)) IS TRUE AS retry_eligible,
           CASE WHEN t.created_at <= sqlc.arg('as_of')::timestamptz - interval '10 minutes' THEN (
                -- A dispatched candidate already owns its own slot.
                (SELECT count(*) FROM agent_task_queue active
                     WHERE active.agent_id = a.id AND active.id <> t.id
                       AND active.status IN ('dispatched','running','waiting_local_directory')) < a.max_concurrent_tasks
                AND (r.max_concurrent_tasks IS NULL OR (SELECT count(*) FROM agent_task_queue active
                     WHERE active.runtime_id = r.id AND active.id <> t.id
                       AND active.status IN ('dispatched','running','waiting_local_directory')) < r.max_concurrent_tasks)
                AND NOT EXISTS (
                    SELECT 1 FROM agent_task_queue busy WHERE busy.agent_id = a.id
                    AND (busy.status IN ('running','waiting_local_directory')
                         OR busy.started_at > sqlc.arg('as_of')::timestamptz - interval '10 minutes'
                         OR (busy.runtime_id = t.runtime_id AND busy.failure_reason = 'cleanup_unconfirmed'
                             AND busy.result->>'process_cleanup_confirmed' IS DISTINCT FROM 'true'
                             AND (busy.result->>'process_cleanup_check_until')::timestamptz > sqlc.arg('as_of')::timestamptz)))
           ) ELSE false END AS can_open
    FROM agent_task_queue t
    JOIN agent a ON a.id = t.agent_id AND a.archived_at IS NULL
    JOIN agent_runtime r ON r.id = t.runtime_id AND r.workspace_id = a.workspace_id
    LEFT JOIN issue i ON i.id = t.issue_id AND i.workspace_id = a.workspace_id
    WHERE t.status IN ('queued','dispatched') AND t.started_at IS NULL
      -- A normal CI wait follows the 30-minute reviewCIWait in the claim path.
      AND (i.status = 'agent_review'
           AND t.context->'review_ci_delayed' = 'true'::jsonb
           AND t.context->'review_ci_unavailable' = 'false'::jsonb
           AND t.created_at > sqlc.arg('as_of')::timestamptz - interval '30 minutes') IS NOT TRUE
      AND (t.issue_id IS NULL OR (i.status NOT IN ('backlog','blocked','cheese_decision','done','cancelled')
          AND i.triage_state IS NULL AND NOT issue_has_open_blockers(i.workspace_id, i.id)))
      AND NOT EXISTS (SELECT 1 FROM comment c WHERE c.issue_id = t.issue_id AND c.deleted_at IS NULL
          AND c.question IS NOT NULL AND c.question_answered_at IS NULL)
      AND (t.context->>'wakeup_id' IS NULL OR EXISTS (
          SELECT 1 FROM issue_wakeup w WHERE w.id::text = t.context->>'wakeup_id'
          AND w.disabled_at IS NULL AND w.revision::text = t.context->>'wakeup_revision'))
      AND (a.runtime_id = t.runtime_id OR t.pilot_runtime_id IS NOT NULL OR (
          t.capacity_spill_from_runtime_id IS NOT NULL AND EXISTS (
              SELECT 1 FROM agent_runtime_pool_member p WHERE p.agent_id = a.id
                AND p.runtime_id = r.id AND p.workspace_id = a.workspace_id AND p.position IS NOT NULL)))
      AND r.paused_at IS NULL AND pilot_route_allows(t, r)
      AND provider_wait_reason(t, r) IS NULL
      AND NOT runtime_prompt_cache_held(r.id, r.workspace_id, statement_timestamp())
      AND (t.pilot_runtime_id IS NOT NULL OR NOT runtime_fallback_holds_task(
          t.agent_id, t.runtime_id, t.issue_id, t.chat_session_id, t.autopilot_run_id))
      AND (sqlc.narg('scope')::uuid IS NULL OR a.workspace_id = sqlc.narg('scope'))
), waiting AS (
    SELECT workspace_id, agent_id, runtime_id, count(*) FILTER (WHERE retry_eligible) AS queued_count,
           (min(created_at) FILTER (WHERE retry_eligible))::timestamptz AS oldest_queued_at,
           bool_or(can_open AND retry_eligible)::bool AS can_open
    FROM queue_candidates
    GROUP BY workspace_id, agent_id, runtime_id
    HAVING min(created_at) <= sqlc.arg('as_of')::timestamptz - interval '10 minutes'
), cancelled AS (
    -- Keep the same key while the window slides. A success or a gap
    -- longer than the window starts a new cancellation incident.
    SELECT a.workspace_id, a.id AS agent_id, NULL::uuid AS issue_id,
           NULL::uuid AS runtime_id, 'cancel'::text AS cause, (
               SELECT history.id::text FROM (
                   SELECT h.id, h.completed_at,
                          lag(h.completed_at) OVER (ORDER BY h.completed_at, h.id) AS previous_at
                   FROM agent_task_queue h
                   WHERE h.agent_id = a.id AND h.status = 'cancelled'
                     AND h.completed_at > coalesce(ok.completed_at, '-infinity'::timestamptz)
                     AND h.completed_at <= sqlc.arg('as_of')::timestamptz
               ) history
               WHERE history.previous_at IS NULL OR history.completed_at > history.previous_at + interval '30 minutes'
               ORDER BY history.completed_at DESC, history.id DESC LIMIT 1
           ) AS incident
    FROM agent a
    LEFT JOIN LATERAL (
        SELECT t.id, t.completed_at FROM agent_task_queue t
        WHERE t.agent_id = a.id AND t.status = 'completed' AND t.completed_at <= sqlc.arg('as_of')::timestamptz
        ORDER BY t.completed_at DESC, t.id DESC LIMIT 1
    ) ok ON true
    WHERE a.archived_at IS NULL AND EXISTS (
        SELECT 1 FROM agent_task_queue ct
        JOIN agent_runtime r ON r.id = ct.runtime_id AND r.workspace_id = a.workspace_id
        LEFT JOIN issue i ON i.id = ct.issue_id AND i.workspace_id = a.workspace_id
        WHERE ct.agent_id = a.id AND ct.status = 'cancelled'
          AND ct.completed_at >= sqlc.arg('as_of')::timestamptz - interval '30 minutes'
          AND ct.completed_at <= sqlc.arg('as_of')::timestamptz
          AND (ok.id IS NULL OR ct.completed_at > ok.completed_at)
          AND r.paused_at IS NULL AND provider_wait_reason(ct, r) IS NULL
          AND (ct.issue_id IS NULL OR (i.triage_state IS NULL
              AND NOT issue_has_open_blockers(i.workspace_id, i.id)
              AND i.status NOT IN ('backlog','blocked','cheese_decision','done','cancelled')))
        OFFSET 2
    )
), stalls AS (
    SELECT * FROM cancelled
    UNION ALL
    SELECT w.workspace_id, w.agent_id, NULL::uuid, w.runtime_id, 'queue', ''
    FROM waiting w
    UNION ALL
    SELECT i.workspace_id, i.assignee_id, i.id, NULL::uuid, 'issue_cancelled', latest.id::text
    FROM issue i
    JOIN LATERAL (
        SELECT t.id, t.status, t.completed_at FROM agent_task_queue t
        WHERE t.issue_id = i.id
        ORDER BY t.created_at DESC, t.id DESC LIMIT 1
    ) latest ON latest.status = 'cancelled'
    WHERE i.status = 'in_progress' AND i.assignee_type = 'agent' AND i.assignee_id IS NOT NULL
      AND i.triage_state IS NULL
      AND latest.completed_at <= sqlc.arg('as_of')::timestamptz
      AND NOT issue_has_open_blockers(i.workspace_id, i.id)
      AND NOT EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.issue_id = i.id
          AND t.status IN ('queued','deferred','dispatched','running','waiting_local_directory'))
      AND NOT EXISTS (SELECT 1 FROM comment c WHERE c.issue_id = i.id AND c.workspace_id = i.workspace_id
          AND c.deleted_at IS NULL AND c.question IS NOT NULL AND c.question_answered_at IS NULL)
    UNION ALL
    -- One notice per visit to agent_review, even if a retry ends there.
    SELECT i.workspace_id, i.assignee_id, i.id, NULL::uuid, 'review',
           i.id::text || '/' || extract(epoch from i.status_changed_at)::text
    FROM issue i
    LEFT JOIN LATERAL (
        SELECT max(t.completed_at) AS completed_at FROM agent_task_queue t WHERE t.issue_id = i.id
    ) last_run ON true
    WHERE i.status = 'agent_review' AND i.triage_state IS NULL
      AND (i.assignee_type IS NULL OR i.assignee_type IN ('agent', 'squad'))
      AND greatest(i.status_changed_at, last_run.completed_at) <= sqlc.arg('as_of')::timestamptz - interval '10 minutes'
      AND NOT issue_has_open_blockers(i.workspace_id, i.id)
      AND NOT EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.issue_id = i.id
          AND t.status IN ('queued','deferred','dispatched','running','waiting_local_directory'))
      AND NOT EXISTS (SELECT 1 FROM comment c WHERE c.issue_id = i.id AND c.deleted_at IS NULL
          AND c.question IS NOT NULL AND c.question_answered_at IS NULL)
)
SELECT s.workspace_id, s.agent_id, s.issue_id, s.runtime_id, s.cause::text AS cause, s.incident::text AS incident,
       coalesce(a.name, '')::text AS agent_name,
       coalesce(w.issue_prefix || '-' || i.number::text, '')::text AS issue_key,
       coalesce(q.can_open, false)::bool AS can_open,
       coalesce(q.queued_count, 0)::bigint AS queued_count,
       q.oldest_queued_at,
       CASE WHEN s.cause = 'queue' THEN (
           SELECT count(*) FROM agent_task_queue review
           JOIN issue review_issue ON review_issue.id = review.issue_id AND review_issue.workspace_id = s.workspace_id
           WHERE review.agent_id = s.agent_id AND review.runtime_id = s.runtime_id AND review.status = 'queued' AND review.started_at IS NULL
             AND review.context->'review_unknown_author_lab' = 'true'::jsonb
       ) ELSE 0 END::bigint AS unknown_author_review_count
FROM stalls s
JOIN workspace w ON w.id = s.workspace_id
LEFT JOIN waiting q ON s.cause = 'queue' AND q.workspace_id = s.workspace_id AND q.agent_id = s.agent_id AND q.runtime_id = s.runtime_id
LEFT JOIN agent a ON a.id = s.agent_id AND a.workspace_id = w.id
LEFT JOIN issue i ON i.id = s.issue_id AND i.workspace_id = w.id
WHERE workspace_accepts_new_runs(w.id)
  AND (sqlc.narg('scope')::uuid IS NULL OR w.id = sqlc.narg('scope'));

-- name: SyncRuntimeQueueIncidents :many
-- The watchdog serializes observations. The workspace delete fence also
-- protects new incident rows against a concurrent workspace deletion.
WITH workspaces AS MATERIALIZED (
    SELECT w.id FROM workspace w
    WHERE (sqlc.narg('scope')::uuid IS NULL OR w.id = sqlc.narg('scope'))
      AND (w.id = ANY(sqlc.arg('opening_workspaces')::uuid[])
           OR EXISTS (SELECT 1 FROM runtime_queue_stall s WHERE s.workspace_id = w.id))
    FOR KEY SHARE OF w
), opened AS (
    INSERT INTO runtime_queue_stall (workspace_id, machine_key, agent_id, affected_agents)
    SELECT candidate.workspace_id, candidate.machine_key, candidate.agent_id, candidate.affected_agents
    FROM (SELECT unnest(sqlc.arg('opening_workspaces')::uuid[]) AS workspace_id,
                 unnest(sqlc.arg('opening_keys')::text[]) AS machine_key,
                 unnest(sqlc.arg('opening_agents')::uuid[]) AS agent_id,
                 unnest(sqlc.arg('opening_subjects')::text[]) AS affected_agents) candidate
    JOIN workspaces w ON w.id = candidate.workspace_id
    WHERE workspace_accepts_new_runs(w.id)
    ON CONFLICT DO NOTHING
    RETURNING workspace_id, machine_key, agent_id, affected_agents
), cleared AS (
    DELETE FROM runtime_queue_stall s USING workspaces w
    WHERE s.workspace_id = w.id AND NOT (s.machine_key = ANY(sqlc.arg('waiting_keys')::text[]))
    RETURNING s.workspace_id, s.machine_key, s.agent_id, s.affected_agents
)
SELECT workspace_id, machine_key, agent_id, affected_agents, true AS opened FROM opened
UNION ALL
SELECT workspace_id, machine_key, agent_id, affected_agents, false AS opened FROM cleared;

-- name: ListRuntimeQueueFacts :many
SELECT r.id AS runtime_id, waiting.total, waiting.unexplained_over_five, waiting.oldest, waiting.known_reason, waiting.mixed,
       greatest(started.at, dispatched.at)::timestamptz AS last_claim
FROM agent_runtime r
CROSS JOIN LATERAL (
    SELECT count(*) AS total, min(queued.created_at)::timestamptz AS oldest,
           count(*) FILTER (WHERE queued.reason = '' AND queued.created_at <= statement_timestamp() - interval '5 minutes') AS unexplained_over_five,
           coalesce(CASE WHEN min(queued.reason) = max(queued.reason) THEN min(queued.reason) END, '')::text AS known_reason,
           coalesce(min(queued.reason) <> max(queued.reason), false)::bool AS mixed
    FROM (
        SELECT t.created_at, CASE
            WHEN provider_wait_reason(t, r) IS NOT NULL THEN 'quota'
            WHEN r.max_concurrent_tasks IS NOT NULL AND (SELECT count(*) FROM agent_task_queue active
                WHERE active.runtime_id = r.id AND active.status IN ('dispatched','running','waiting_local_directory')) >= r.max_concurrent_tasks THEN 'busy'
            WHEN (SELECT count(*) FROM agent_task_queue active WHERE active.agent_id = t.agent_id
                AND active.status IN ('dispatched','running','waiting_local_directory')) >= a.max_concurrent_tasks
                OR EXISTS (SELECT 1 FROM agent_task_queue active WHERE active.agent_id = t.agent_id
                    AND active.status IN ('dispatched','running','waiting_local_directory')
                    AND active.issue_id IS NOT DISTINCT FROM t.issue_id
                    AND active.chat_session_id IS NOT DISTINCT FROM t.chat_session_id
                    AND active.doc_id IS NOT DISTINCT FROM t.doc_id
                    AND active.autopilot_run_id IS NULL AND t.autopilot_run_id IS NULL
                    AND coalesce(t.issue_id, t.chat_session_id, t.doc_id) IS NOT NULL) THEN 'agent_busy'
            ELSE ''
        END AS reason
        FROM agent_task_queue t
        JOIN agent a ON a.id = t.agent_id AND a.workspace_id = r.workspace_id
        WHERE t.runtime_id = r.id AND t.status = 'queued' AND t.started_at IS NULL AND t.completed_at IS NULL
    ) queued
) waiting
LEFT JOIN LATERAL (
    SELECT t.started_at AS at
    FROM agent_task_queue t
    WHERE t.runtime_id = r.id AND t.started_at IS NOT NULL
    ORDER BY started_at DESC
    LIMIT 1
) started ON true
CROSS JOIN LATERAL (
    SELECT max(coalesce(t.first_dispatched_at, t.dispatched_at))::timestamptz AS at
    FROM agent_task_queue t
    WHERE t.runtime_id = r.id AND t.status = 'dispatched'
) dispatched
WHERE r.id = ANY(sqlc.arg('runtime_ids')::uuid[]);
