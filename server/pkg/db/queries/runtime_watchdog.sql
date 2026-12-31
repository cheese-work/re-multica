-- name: ListRuntimeStalls :many
-- At most one queued task per agent. A recent start or work in flight is
-- evidence of progress. Keep admission predicates aligned with ClaimTask.
WITH waiting AS (
    SELECT DISTINCT ON (a.id) a.workspace_id, a.id AS agent_id, t.issue_id,
           'queue'::text AS cause, t.id AS task_id
    FROM agent_task_queue t
    JOIN agent a ON a.id = t.agent_id AND a.archived_at IS NULL
    JOIN agent_runtime r ON r.id = t.runtime_id AND r.workspace_id = a.workspace_id
    LEFT JOIN issue i ON i.id = t.issue_id AND i.workspace_id = a.workspace_id
    WHERE t.status IN ('queued','dispatched') AND t.started_at IS NULL
      AND greatest(t.created_at, t.not_before) <= sqlc.arg('as_of')::timestamptz - interval '10 minutes'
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
      AND NOT EXISTS (
          SELECT 1 FROM agent_task_queue busy WHERE busy.agent_id = a.id
          AND (busy.status IN ('running','waiting_local_directory')
               OR busy.started_at > sqlc.arg('as_of')::timestamptz - interval '10 minutes'
               OR (busy.runtime_id = t.runtime_id AND busy.failure_reason = 'cleanup_unconfirmed'
                   AND busy.result->>'process_cleanup_confirmed' IS DISTINCT FROM 'true'
                   AND (busy.result->>'process_cleanup_check_until')::timestamptz > sqlc.arg('as_of')::timestamptz)))
    ORDER BY a.id, t.created_at, t.id
), cancelled AS (
    -- Keep the same key while the window slides. A success or a gap
    -- longer than the window starts a new cancellation incident.
    SELECT a.workspace_id, a.id AS agent_id, NULL::uuid AS issue_id, NULL::uuid AS task_id,
           'cancel'::text AS cause, (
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
    -- The representative task can change during the same stall. A start
    -- establishes a new incident boundary for the agent.
    SELECT w.workspace_id, w.agent_id, w.issue_id, w.task_id, w.cause,
           w.agent_id::text || '/' || coalesce(last_start.id::text, 'first')
    FROM waiting w
    LEFT JOIN LATERAL (
        SELECT t.id FROM agent_task_queue t
        WHERE t.agent_id = w.agent_id AND t.started_at <= sqlc.arg('as_of')::timestamptz
        ORDER BY t.started_at DESC, t.id DESC LIMIT 1
    ) last_start ON true
    WHERE NOT EXISTS (SELECT 1 FROM cancelled c WHERE c.agent_id = w.agent_id)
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
SELECT s.workspace_id, s.issue_id, s.task_id, s.cause::text AS cause, s.incident::text AS incident,
       coalesce(a.name, '')::text AS agent_name,
       coalesce(w.issue_prefix || '-' || i.number::text, '')::text AS issue_key
FROM stalls s
JOIN workspace w ON w.id = s.workspace_id
LEFT JOIN agent a ON a.id = s.agent_id AND a.workspace_id = w.id
LEFT JOIN issue i ON i.id = s.issue_id AND i.workspace_id = w.id
WHERE workspace_accepts_new_runs(w.id)
  AND (sqlc.narg('scope')::uuid IS NULL OR w.id = sqlc.narg('scope'));
