-- name: ListRuntimeStalls :many
-- Open only when an overdue run could start and the agent is idle.
-- Keep the incident open while any eligible run is overdue.
WITH queue_candidates AS (
    SELECT a.workspace_id, a.id AS agent_id, t.created_at,
           -- Retry timing affects opening and notice counts, but never closes an incident.
           (t.not_before IS NULL OR t.not_before <= sqlc.arg('as_of')::timestamptz
           OR (i.status = 'agent_review' AND t.context->'review_ci_delayed' = 'true'::jsonb)
           OR (jsonb_typeof(t.context->'claim_source_failures') = 'number'
               AND t.context->'claim_source_failures' > '0'::jsonb)) IS TRUE AS retry_eligible,
           -- The 30-minute reviewCIWait suppresses opening only.
           (i.status = 'agent_review'
           AND t.context->'review_ci_delayed' = 'true'::jsonb
           AND t.context->'review_ci_unavailable' = 'false'::jsonb
           AND t.created_at > sqlc.arg('as_of')::timestamptz - interval '30 minutes') IS NOT TRUE AS ci_eligible,
           r.paused_at IS NULL AS runtime_ready,
           ((r.paused_at IS NOT NULL OR r.status = 'offline') AND a.runtime_id = r.id) AS primary_unavailable,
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
      AND pilot_route_allows(t, r)
      AND provider_wait_reason(t, r) IS NULL
      AND NOT runtime_prompt_cache_held(r.id, r.workspace_id, statement_timestamp())
      AND (t.pilot_runtime_id IS NOT NULL OR NOT runtime_fallback_holds_task(
          t.agent_id, t.runtime_id, t.issue_id, t.chat_session_id, t.autopilot_run_id))
      AND (sqlc.narg('scope')::uuid IS NULL OR a.workspace_id = sqlc.narg('scope'))
), waiting AS (
    SELECT workspace_id, agent_id, count(*) FILTER (WHERE retry_eligible AND ci_eligible AND (runtime_ready OR primary_unavailable)) AS queued_count,
           (min(created_at) FILTER (WHERE retry_eligible AND ci_eligible AND (runtime_ready OR primary_unavailable)))::timestamptz AS oldest_queued_at,
           bool_or(can_open AND retry_eligible AND ci_eligible AND runtime_ready)::bool AS can_open,
           bool_or(primary_unavailable AND retry_eligible AND ci_eligible
               AND created_at <= sqlc.arg('as_of')::timestamptz - interval '10 minutes')::bool AS primary_unavailable
    FROM queue_candidates
    GROUP BY workspace_id, agent_id
    HAVING min(created_at) <= sqlc.arg('as_of')::timestamptz - interval '10 minutes'
), cancelled AS (
    -- Keep the same key while the window slides. A success or a gap
    -- longer than the window starts a new cancellation incident.
    SELECT a.workspace_id, a.id AS agent_id, NULL::uuid AS issue_id,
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
    SELECT w.workspace_id, w.agent_id, NULL::uuid, 'queue', ''
    FROM waiting w
    UNION ALL
    SELECT i.workspace_id, i.assignee_id, i.id, 'issue_cancelled', latest.id::text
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
    SELECT i.workspace_id, i.assignee_id, i.id, 'review',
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
SELECT s.workspace_id, s.agent_id, s.issue_id, s.cause::text AS cause, s.incident::text AS incident,
       coalesce(a.name, '')::text AS agent_name,
       coalesce(w.issue_prefix || '-' || i.number::text, '')::text AS issue_key,
       coalesce(q.can_open, false)::bool AS can_open,
       coalesce(q.queued_count, 0)::bigint AS queued_count,
       q.oldest_queued_at, coalesce(q.primary_unavailable, false)::bool AS primary_unavailable,
       CASE WHEN s.cause = 'queue' THEN (
           SELECT count(*) FROM agent_task_queue review
           JOIN issue review_issue ON review_issue.id = review.issue_id AND review_issue.workspace_id = s.workspace_id
           WHERE review.agent_id = s.agent_id AND review.status = 'queued' AND review.started_at IS NULL
             AND review.context->'review_unknown_author_lab' = 'true'::jsonb
       ) ELSE 0 END::bigint AS unknown_author_review_count
FROM stalls s
JOIN workspace w ON w.id = s.workspace_id
LEFT JOIN waiting q ON s.cause = 'queue' AND q.workspace_id = s.workspace_id AND q.agent_id = s.agent_id
LEFT JOIN agent a ON a.id = s.agent_id AND a.workspace_id = w.id
LEFT JOIN issue i ON i.id = s.issue_id AND i.workspace_id = w.id
WHERE workspace_accepts_new_runs(w.id)
  AND (sqlc.narg('scope')::uuid IS NULL OR w.id = sqlc.narg('scope'));

-- name: SyncRuntimeQueueIncidents :many
-- Take the workspace delete fence before touching its incident rows.
WITH workspaces AS MATERIALIZED (
    SELECT w.id FROM workspace w
    WHERE (sqlc.narg('scope')::uuid IS NULL OR w.id = sqlc.narg('scope'))
      AND (EXISTS (SELECT 1 FROM agent a
                   WHERE a.workspace_id = w.id AND a.id = ANY(sqlc.arg('stalled_agent_ids')::uuid[]))
           OR EXISTS (SELECT 1 FROM agent_queue_stall s WHERE s.workspace_id = w.id))
    FOR KEY SHARE OF w
), opened AS (
    INSERT INTO agent_queue_stall (workspace_id, agent_id, incident_id, action_notified)
    SELECT a.workspace_id, a.id, gen_random_uuid(),
           a.id = ANY(sqlc.arg('action_agent_ids')::uuid[]) AND r.owner_id IS NOT NULL
               AND (r.paused_at IS NOT NULL OR r.status = 'offline')
    FROM agent a JOIN workspaces w ON w.id = a.workspace_id
    LEFT JOIN agent_runtime r ON r.id = a.runtime_id AND r.workspace_id = a.workspace_id
    WHERE a.id = ANY(sqlc.arg('stalled_agent_ids')::uuid[])
      AND a.archived_at IS NULL AND workspace_accepts_new_runs(w.id)
    FOR KEY SHARE OF a
    ON CONFLICT (workspace_id, agent_id) DO UPDATE SET action_notified = true,
        incident_id = coalesce(agent_queue_stall.incident_id, excluded.incident_id)
    WHERE excluded.action_notified AND (NOT agent_queue_stall.action_notified OR EXISTS (
        SELECT 1 FROM inbox_item notice
        WHERE notice.workspace_id = agent_queue_stall.workspace_id
          AND notice.type = 'runtime_queue_notice'
          AND ((NOT notice.details ? 'machine_queue_key'
                AND notice.details->>'incident_id' = agent_queue_stall.incident_id::text
                AND notice.details->>'runtime_stall' = 'queue/action_done')
            OR notice.details->>('queue_member_' || agent_queue_stall.incident_id::text) = 'queue/action_done')))
    RETURNING workspace_id, agent_id, incident_id, action_notified
), cleared AS (
    DELETE FROM agent_queue_stall s USING workspaces w
    WHERE s.workspace_id = w.id
      AND NOT (s.agent_id = ANY(sqlc.arg('waiting_agent_ids')::uuid[]))
    RETURNING s.workspace_id, s.agent_id, s.incident_id, s.action_notified
), changes AS (
    SELECT workspace_id, agent_id, incident_id, 'action'::text AS transition FROM opened WHERE action_notified
    UNION ALL
    SELECT workspace_id, agent_id, incident_id, 'recovered'::text FROM cleared
    WHERE action_notified OR incident_id IS NULL
    UNION ALL
    SELECT s.workspace_id, s.agent_id, s.incident_id, 'action_done'::text
    FROM agent_queue_stall s
    JOIN workspaces w ON w.id = s.workspace_id
    JOIN agent a ON a.id = s.agent_id AND a.workspace_id = s.workspace_id
    JOIN agent_runtime r ON r.id = a.runtime_id AND r.workspace_id = s.workspace_id
    WHERE s.action_notified AND s.agent_id = ANY(sqlc.arg('waiting_agent_ids')::uuid[])
      AND r.status <> 'offline' AND r.paused_at IS NULL
)
SELECT c.workspace_id, a.name AS agent_name, c.agent_id, c.incident_id, c.transition::text,
       (prior.agent_id IS NOT NULL AND prior.incident_id IS NULL)::bool AS legacy_incident,
       r.owner_id AS runtime_owner_id, r.id AS runtime_id,
       coalesce(nullif(r.custom_name, ''), r.name, '')::text AS runtime_name,
       coalesce(r.status = 'offline' AND r.paused_at IS NULL, false)::bool AS runtime_offline
FROM changes c
JOIN agent a ON a.id = c.agent_id AND a.workspace_id = c.workspace_id
LEFT JOIN agent_runtime r ON r.id = a.runtime_id AND r.workspace_id = a.workspace_id
LEFT JOIN agent_queue_stall prior ON prior.agent_id = c.agent_id AND prior.workspace_id = c.workspace_id;

-- name: AgentQueueStalled :one
SELECT EXISTS (SELECT 1 FROM agent_queue_stall WHERE workspace_id = $1 AND agent_id = $2);

-- name: RecoverRuntimeQueueNotice :many
-- For incidents carried over from older servers, the latest notice per recipient
-- identifies the old incident if recovery has not already been sent.
WITH legacy_latest AS (
    SELECT DISTINCT ON (item.recipient_id) item.id FROM inbox_item item
    WHERE sqlc.narg('incident_id')::uuid IS NULL
      AND item.workspace_id = sqlc.arg('workspace_id') AND item.type = 'runtime_queue_notice'
      AND details->>'agent_id' = sqlc.arg('agent_id')::text
      AND NOT (details ? 'incident_id')
    ORDER BY recipient_id, created_at DESC, id DESC
)
UPDATE inbox_item AS notice SET read = true, severity = 'info',
    title = sqlc.arg('title'), body = sqlc.arg('body'),
    details = jsonb_set(details - 'runtime_id' - 'machine_queue_wait', '{runtime_stall}', to_jsonb(sqlc.arg('phase')::text))
WHERE notice.workspace_id = sqlc.arg('workspace_id') AND notice.type = 'runtime_queue_notice'
  AND NOT details ? 'machine_queue_key'
  AND details->>'agent_id' = sqlc.arg('agent_id')::text
  AND (details->>'runtime_stall' = 'queue/stalled'
       OR (sqlc.arg('phase')::text = 'queue/recovered' AND details->>'runtime_stall' = 'queue/action_done'))
  AND (details->>'incident_id' = sqlc.narg('incident_id')::uuid::text
       OR notice.id IN (SELECT legacy_latest.id FROM legacy_latest))
RETURNING notice.id, notice.recipient_id;

-- name: AdoptLegacyRuntimeQueueNotice :one
-- Reuse the original row only if it is still the latest legacy notice.
UPDATE inbox_item AS notice
SET title = sqlc.arg('title'), body = sqlc.arg('body'),
    details = sqlc.arg('details'), severity = 'attention', read = false, archived = false
WHERE notice.id = (
    SELECT item.id FROM inbox_item item
    WHERE item.workspace_id = sqlc.arg('workspace_id') AND item.recipient_id = sqlc.arg('recipient_id')
      AND item.recipient_type = 'member' AND item.type = 'runtime_queue_notice'
      AND item.details->>'agent_id' = sqlc.arg('agent_id')::text AND NOT (item.details ? 'incident_id')
    ORDER BY item.created_at DESC, item.id DESC LIMIT 1
) AND notice.details->>'runtime_stall' = 'queue/stalled'
RETURNING notice.id;

-- name: RestoreRuntimeQueueNotice :one
UPDATE inbox_item
SET title = sqlc.arg('title'), body = sqlc.arg('body'),
    details = sqlc.arg('details'), severity = 'attention', read = false, archived = false
WHERE workspace_id = sqlc.arg('workspace_id') AND recipient_id = sqlc.arg('recipient_id')
  AND type = 'runtime_queue_notice'
  AND NOT details ? 'machine_queue_key'
  AND details->>'incident_id' = sqlc.arg('incident_id')::text
  AND details->>'runtime_stall' = 'queue/action_done'
RETURNING id;

-- name: ListOrphanedMachineQueueMembers :many
-- Teardown may delete an incident before the watchdog can emit its transition.
SELECT DISTINCT notice.workspace_id, member.key::text AS member_key
FROM inbox_item notice
CROSS JOIN LATERAL jsonb_object_keys(notice.details) member(key)
WHERE notice.type = 'runtime_queue_notice' AND notice.recipient_type = 'member'
  AND notice.details ? 'machine_queue_key'
  AND notice.details->>'runtime_stall' IN ('queue/stalled', 'queue/action_done')
  AND (sqlc.narg('scope')::uuid IS NULL OR notice.workspace_id = sqlc.narg('scope'))
  AND starts_with(member.key, 'queue_member_')
  AND NOT EXISTS (
      SELECT 1 FROM agent_queue_stall stall
      WHERE stall.workspace_id = notice.workspace_id
        AND 'queue_member_' || stall.incident_id::text = member.key
  );

-- name: UpdateMachineQueueNotice :many
-- The watchdog lock serializes joins, transitions and new notice creation.
WITH input AS (
    SELECT sqlc.arg('phase')::text AS phase, sqlc.arg('member_key')::text AS member_key,
           sqlc.arg('machine_key')::text AS machine_key
), candidates AS (
    SELECT item.id, item.details, item.details->>'runtime_stall' AS previous_phase,
           item.details ? input.member_key AS existing_member, input.phase, input.member_key
    FROM inbox_item item CROSS JOIN input
    WHERE item.workspace_id = sqlc.arg('workspace_id') AND item.type = 'runtime_queue_notice'
      AND item.recipient_type = 'member' AND item.details ? 'machine_queue_key'
      AND item.details->>'runtime_stall' IN ('queue/stalled', 'queue/action_done')
      AND CASE WHEN input.phase = 'queue/stalled' THEN
          item.recipient_id = sqlc.narg('recipient_id')::uuid
          AND item.details->>'machine_queue_key' = input.machine_key
      ELSE item.details ? input.member_key AND item.details->>input.member_key <> input.phase END
), selected AS (
    SELECT * FROM candidates
    ORDER BY id DESC
    LIMIT (CASE WHEN sqlc.arg('phase')::text = 'queue/stalled' THEN 1 END)
), members AS (
    SELECT *, CASE WHEN phase = 'queue/recovered' THEN details - member_key
                   ELSE jsonb_set(details, ARRAY[member_key], to_jsonb(phase)) END AS updated_details
    FROM selected
), aggregate AS (
    SELECT members.*, phase_counts.next_phase
    FROM members CROSS JOIN LATERAL (
        SELECT CASE WHEN bool_or(entry.value = 'queue/stalled') THEN 'queue/stalled'
                    WHEN count(*) > 0 THEN 'queue/action_done'
                    ELSE 'queue/recovered' END AS next_phase
        FROM jsonb_each_text(members.updated_details) entry
        WHERE starts_with(entry.key, 'queue_member_')
    ) phase_counts
), transitions AS (
    SELECT *, (previous_phase = 'queue/action_done' AND next_phase = 'queue/stalled') AS reopened
    FROM aggregate
)
UPDATE inbox_item notice SET
    details = jsonb_set(CASE
        WHEN tr.next_phase <> 'queue/stalled' THEN tr.updated_details - 'runtime_id' - 'machine_queue_wait'
        WHEN tr.phase = 'queue/stalled' THEN
            (CASE WHEN tr.existing_member THEN tr.updated_details ELSE tr.updated_details - 'agent_id' END)
            || sqlc.arg('display_details')::jsonb
        ELSE tr.updated_details END, '{runtime_stall}', to_jsonb(tr.next_phase)),
    title = CASE tr.next_phase WHEN 'queue/stalled' THEN 'Machine queue is stalled'
                              WHEN 'queue/action_done' THEN 'Machine queue can resume'
                              ELSE 'Machine queue stall cleared' END,
    body = CASE WHEN tr.next_phase = 'queue/recovered' THEN 'No eligible run has been waiting for 10 minutes.'
                WHEN tr.next_phase = 'queue/action_done' THEN 'Queued runs are still waiting to start.'
                WHEN tr.phase = 'queue/stalled' THEN sqlc.arg('stalled_body')::text ELSE notice.body END,
    severity = CASE WHEN tr.next_phase = 'queue/stalled' THEN 'attention' ELSE 'info' END,
    read = CASE WHEN tr.reopened THEN false
                WHEN tr.next_phase <> 'queue/stalled' AND tr.next_phase <> tr.previous_phase THEN true
                ELSE notice.read END,
    archived = CASE WHEN tr.reopened THEN false ELSE notice.archived END
FROM transitions tr WHERE notice.id = tr.id
RETURNING notice.id, notice.recipient_id, coalesce(tr.reopened, false)::bool AS reopened,
          (tr.next_phase <> 'queue/stalled' AND tr.next_phase <> tr.previous_phase)::bool AS settled;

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
            -- Same count as the claim: see CountTasksOnLostRuntimes.
            WHEN (SELECT count(*) FROM agent_task_queue active WHERE active.agent_id = t.agent_id
                AND active.status IN ('dispatched','running','waiting_local_directory')
                AND NOT EXISTS (SELECT 1 FROM agent_runtime lost WHERE lost.id = active.runtime_id
                    AND lost.id <> r.id AND lost.status = 'offline')) >= a.max_concurrent_tasks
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
