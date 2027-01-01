-- name: ListStuckWorkOwners :many
SELECT workspace_id, user_id FROM member
WHERE role = ANY(sqlc.arg('workspace_grants')::text[])
  AND (sqlc.narg('workspace')::uuid IS NULL OR workspace_id = sqlc.narg('workspace'))
ORDER BY workspace_id, user_id;

-- name: GetStuckWorkDigest :one
SELECT digest_day, stuck_count FROM stuck_work_digest
WHERE workspace_id = $1 AND recipient_id = $2;

-- name: SaveStuckWorkDigest :exec
INSERT INTO stuck_work_digest (workspace_id, recipient_id, digest_day, stuck_count)
SELECT sqlc.arg(workspace_id)::uuid, sqlc.arg(recipient_id)::uuid, sqlc.arg(digest_day)::date, sqlc.arg(stuck_count)::int
WHERE EXISTS (SELECT 1 FROM workspace WHERE workspace.id = sqlc.arg(workspace_id) FOR KEY SHARE)
ON CONFLICT (workspace_id, recipient_id) DO UPDATE
SET digest_day = EXCLUDED.digest_day, stuck_count = EXCLUDED.stuck_count
WHERE stuck_work_digest.digest_day < EXCLUDED.digest_day;

-- name: ListStuckWorkCandidates :many
SELECT i.id, i.status,
       (greatest(i.updated_at, i.last_activity_at) < sqlc.arg('idle_before')::timestamptz)::bool AS idle
FROM issue i
WHERE i.workspace_id = sqlc.arg('workspace_id')
  AND (i.id = ANY(sqlc.arg('blocker_ids')::uuid[]) OR
       (i.status IN ('blocked','in_progress') AND greatest(i.updated_at, i.last_activity_at) < sqlc.arg('idle_before')))
  AND (sqlc.narg('hidden')::uuid[] IS NULL OR i.project_id IS NULL OR NOT (i.project_id = ANY(sqlc.narg('hidden'))))
  AND NOT EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.issue_id = i.id
      AND t.status IN ('queued','deferred','dispatched','running','waiting_local_directory'));

-- name: ListStuckWorkDependents :many
SELECT i.id FROM issue i WHERE i.workspace_id = sqlc.arg('workspace_id')
  AND i.status NOT IN ('done','cancelled')
  AND NOT EXISTS (SELECT 1 FROM issue_status s WHERE s.workspace_id = i.workspace_id
                  AND s.key = i.status AND s.category IN ('done','closed'))
  AND (sqlc.narg('hidden')::uuid[] IS NULL OR i.project_id IS NULL OR NOT (i.project_id = ANY(sqlc.narg('hidden'))))
  AND issue_has_open_blockers(i.workspace_id, i.id);

-- name: ListScheduledAutopilotFailures :many
-- A success from any source ends the outage. Only scheduled failures start one.
SELECT a.id, a.title, a.workspace_id, a.project_id,
       COALESCE(success.id::text, 'first')::text AS incident
FROM autopilot a
LEFT JOIN LATERAL (
    SELECT r.id, COALESCE(r.completed_at, r.triggered_at) AS ended_at
    FROM autopilot_run r
    WHERE r.autopilot_id = a.id AND r.status = 'completed'
    ORDER BY COALESCE(r.completed_at, r.triggered_at) DESC, r.id DESC LIMIT 1
) success ON true
WHERE (sqlc.narg('workspace')::uuid IS NULL OR a.workspace_id = sqlc.narg('workspace'))
  AND (sqlc.narg('autopilot')::uuid IS NULL OR a.id = sqlc.narg('autopilot'))
  AND a.status = 'active'
  AND NOT EXISTS (SELECT 1 FROM scheduled_autopilot_alert alert WHERE alert.autopilot_id = a.id
                  AND alert.incident = COALESCE(success.id::text, 'first'))
  AND EXISTS (
    SELECT 1 FROM autopilot_run r
    WHERE r.autopilot_id = a.id AND r.source = 'schedule' AND r.status IN ('failed','cancelled')
      AND (success.id IS NULL OR (COALESCE(r.completed_at, r.triggered_at), r.id) > (success.ended_at, success.id))
    HAVING count(*) >= 2
       AND max(COALESCE(r.completed_at, r.triggered_at)) >= sqlc.arg('recent_since')::timestamptz
  );

-- name: ClaimScheduledAutopilotAlert :one
INSERT INTO scheduled_autopilot_alert (autopilot_id, incident)
SELECT a.id, sqlc.arg(incident)::text FROM autopilot a WHERE a.id = sqlc.arg(autopilot_id)::uuid
  AND EXISTS (SELECT 1 FROM workspace WHERE workspace.id = a.workspace_id FOR KEY SHARE) FOR KEY SHARE OF a
ON CONFLICT (autopilot_id) DO UPDATE SET incident = EXCLUDED.incident
WHERE scheduled_autopilot_alert.incident <> EXCLUDED.incident
RETURNING autopilot_id;

-- name: ListIncompleteIssueWaits :many
-- One row per idle issue, even when multiple rules lack the same field.
-- For a status change, select a single issue regardless of age.
-- Queued work and unscheduled backlog are outside the wait audit.
WITH candidates AS (
    SELECT i.*, CASE WHEN i.assignee_type = 'member' THEN i.assignee_id END AS member_assignee_id,
           (COALESCE(i.assignee_type = 'member', false) OR i.status = 'cheese_decision') AS human_wait
    FROM issue i
    LEFT JOIN issue_status s ON s.workspace_id = i.workspace_id AND s.key = i.status
    WHERE i.workspace_id = @workspace_id
      AND i.status NOT IN ('backlog','todo','done','cancelled')
      AND COALESCE(s.category, 'started') NOT IN ('unstarted','done','closed')
      AND ((sqlc.narg('issue_id')::uuid IS NOT NULL AND i.id = sqlc.narg('issue_id'))
           OR (sqlc.narg('issue_id')::uuid IS NULL
               AND greatest(i.updated_at, i.last_activity_at) < sqlc.narg('idle_before')::timestamptz))
      AND (sqlc.narg('hidden')::uuid[] IS NULL OR i.project_id IS NULL OR NOT (i.project_id = ANY(sqlc.narg('hidden'))))
      AND NOT EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.issue_id = i.id
          AND t.status IN ('queued','deferred','dispatched','running','waiting_local_directory'))
), fields AS (
    SELECT i.id, i.revision, i.status,
        CASE WHEN i.human_wait OR (COALESCE(card.has_event, false) AND NOT COALESCE(w.has_event, false)) THEN
            COALESCE(card.has_event, false)
        ELSE
            COALESCE(w.has_event, false)
            OR issue_has_open_blockers(i.workspace_id, i.id)
            OR (EXISTS (SELECT 1 FROM issue_wakeup rule
                WHERE rule.workspace_id = i.workspace_id AND rule.issue_id = i.id
                  AND rule.enabled AND rule.system_rule = 'child_done')
              AND EXISTS (SELECT 1 FROM issue child
                WHERE child.workspace_id = i.workspace_id AND child.parent_issue_id = i.id
                  AND child.status NOT IN ('done','cancelled')
                  AND NOT EXISTS (SELECT 1 FROM issue_status cs
                      WHERE cs.workspace_id = child.workspace_id AND cs.key = child.status
                        AND cs.category IN ('done','closed'))))
        END AS has_event,
        CASE WHEN i.human_wait OR (COALESCE(card.has_event, false) AND NOT COALESCE(w.has_event, false)) THEN
            COALESCE(card.has_recipient, false)
            OR EXISTS (SELECT 1 FROM member m WHERE m.workspace_id = i.workspace_id
                AND m.user_id = i.member_assignee_id)
        ELSE
            COALESCE(w.has_event, false)
            OR EXISTS (SELECT 1 FROM agent a WHERE a.workspace_id = i.workspace_id
                AND a.id = i.assignee_id AND i.assignee_type = 'agent')
        END AS has_owner,
        i.due_date IS NOT NULL OR (
            NOT i.human_wait
            AND COALESCE(w.has_deadline, false)
        ) AS has_deadline
    FROM candidates i
    LEFT JOIN LATERAL (
        SELECT bool_or(true) AS has_event, bool_or(m.user_id IS NOT NULL) AS has_recipient
        FROM comment c
        LEFT JOIN inbox_item n ON n.workspace_id = c.workspace_id AND n.issue_id = c.issue_id
          AND n.type = 'agent_question' AND n.recipient_type = 'member'
          AND n.details->>'comment_id' = c.id::text
        LEFT JOIN member m ON m.workspace_id = c.workspace_id AND m.user_id = n.recipient_id
        WHERE (i.human_wait OR COALESCE(c.question->>'holds_step', '') <> '')
          AND c.workspace_id = i.workspace_id AND c.issue_id = i.id
          AND c.question IS NOT NULL AND c.question_answered_at IS NULL AND c.deleted_at IS NULL
    ) card ON true
    LEFT JOIN LATERAL (
        SELECT bool_or(true) AS has_event,
               bool_or(w.kind = 'at' OR (w.expires_at IS NOT NULL AND w.on_timeout = 'wake')) AS has_deadline
        FROM issue_wakeup w
        JOIN agent a ON a.id = w.agent_id AND a.workspace_id = w.workspace_id
        WHERE w.workspace_id = i.workspace_id AND w.issue_id = i.id AND w.enabled
          AND w.system_rule IS NULL AND w.mode = 'once'
          AND (w.kind = 'at' AND w.next_fire_at IS NOT NULL
               OR w.kind = 'event' AND w.filter_task_id IS NOT NULL
                   AND w.event_types && ARRAY['task.completed', 'task.failed', 'task.cancelled']::text[]
               OR w.condition->>'type' IS NOT NULL
                   AND (w.condition->>'type', COALESCE(w.condition->>'event', ''))
                       <> ('pull_request', 'conflicts'))
    ) w ON true
)
SELECT id, revision, status, NOT has_event AS missing_end_event, NOT has_owner AS missing_owner,
       NOT has_deadline AS missing_deadline
FROM fields
WHERE NOT (has_event AND has_owner AND has_deadline)
ORDER BY id;

-- name: ListOverdueIssueWaitCandidates :many
-- Preview a first wake or an escalation after a completed native deadline follow-up.
SELECT i.id, i.assignee_id, i.due_date,
    COALESCE(followup.status = 'completed' AND followup.completed_at IS NOT NULL, false)::boolean AS second_miss
FROM issue i
JOIN agent a ON a.workspace_id = i.workspace_id AND a.id = i.assignee_id
LEFT JOIN issue_status s ON s.workspace_id = i.workspace_id AND s.key = i.status
LEFT JOIN issue_deadline deadline ON deadline.workspace_id = i.workspace_id AND deadline.issue_id = i.id
LEFT JOIN issue_wakeup timer ON timer.id = deadline.wakeup_id
    AND timer.workspace_id = i.workspace_id AND timer.issue_id = i.id
LEFT JOIN agent_task_queue followup ON followup.id = timer.last_task_id
    AND followup.issue_id = i.id
    AND followup.agent_id = i.assignee_id
WHERE i.workspace_id = @workspace_id
  AND i.assignee_type = 'agent' AND a.archived_at IS NULL
  AND i.status NOT IN ('backlog','todo','done','cancelled','cheese_decision')
  AND COALESCE(s.category, 'started') NOT IN ('unstarted','done','closed')
  AND i.due_date < @today::date
  AND (followup.status IS DISTINCT FROM 'completed'
       OR followup.completed_at IS NULL
       OR followup.completed_at <= @followup_before::timestamptz)
  AND NOT EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.issue_id = i.id
      AND t.status IN ('queued','deferred','dispatched','running','waiting_local_directory'))
  AND NOT EXISTS (SELECT 1 FROM comment c WHERE c.workspace_id = i.workspace_id AND c.issue_id = i.id
      AND c.question IS NOT NULL AND c.question_answered_at IS NULL AND c.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM issue_wakeup w
      WHERE w.workspace_id = i.workspace_id AND w.issue_id = i.id AND w.enabled
        AND ((w.kind IN ('at','every','cron') AND w.next_fire_at IS NOT NULL)
          OR (w.kind = 'event' AND w.expires_at IS NOT NULL AND w.on_timeout = 'wake')))
ORDER BY i.id;

-- name: ListMergedIssueWaitCandidates :many
-- Several dependent waits can refer to the same acceptance step.
SELECT target.id, extract(epoch FROM target.status_changed_at)::text AS episode
FROM issue target
LEFT JOIN issue_status status ON status.workspace_id = target.workspace_id AND status.key = target.status
WHERE target.workspace_id = @workspace_id AND target.status = 'merged'
  AND COALESCE(status.category, 'started') NOT IN ('done','closed')
  AND EXISTS (
      SELECT 1 FROM issue_wakeup w
      JOIN issue waiter ON waiter.workspace_id = w.workspace_id AND waiter.id = w.issue_id
      LEFT JOIN issue_status ws ON ws.workspace_id = waiter.workspace_id AND ws.key = waiter.status
      WHERE w.workspace_id = target.workspace_id AND w.enabled AND w.kind = 'event'
        AND (w.expires_at IS NULL OR w.expires_at > @as_of::timestamptz)
        AND w.condition->>'type' = 'other_issue' AND w.condition->>'state' = 'done'
        AND w.condition->>'issue_id' = target.id::text
        AND waiter.status NOT IN ('done','cancelled')
        AND COALESCE(ws.category, 'started') NOT IN ('done','closed')
  )
ORDER BY target.id;

-- name: ClaimIssueWaitPreview :one
-- The unique key prevents two sweeps from logging the same episode.
INSERT INTO issue_wait_preview (workspace_id, issue_id, reason, episode)
SELECT i.workspace_id, i.id, @reason, @episode
FROM issue i
WHERE i.workspace_id = @workspace_id AND i.id = @issue_id
  AND EXISTS (SELECT 1 FROM workspace WHERE workspace.id = i.workspace_id FOR KEY SHARE)
FOR KEY SHARE OF i
ON CONFLICT DO NOTHING
RETURNING issue_id;

-- name: ListWaitingBoardCandidates :many
WITH candidates AS (
    SELECT i.id, extract(epoch FROM i.status_changed_at)::text AS episode,
        CASE
        WHEN EXISTS (
            SELECT 1 FROM issue_wakeup w
            WHERE w.workspace_id = i.workspace_id AND w.issue_id = i.id AND w.enabled
              AND w.system_rule = 'child_done'
        ) AND EXISTS (
            SELECT 1 FROM issue child
            LEFT JOIN issue_status cs ON cs.workspace_id = child.workspace_id AND cs.key = child.status
            WHERE child.workspace_id = i.workspace_id AND child.parent_issue_id = i.id
              AND child.status NOT IN ('done','cancelled')
              AND COALESCE(cs.category, 'started') NOT IN ('done','closed')
        ) THEN 'children'
        WHEN EXISTS (
            SELECT 1 FROM issue_wakeup w
            WHERE w.workspace_id = i.workspace_id AND w.issue_id = i.id AND w.enabled
              AND w.kind = 'at' AND w.mode = 'once' AND w.next_fire_at > @as_of::timestamptz
              AND w.system_rule IS NULL
              AND NOT EXISTS (
                  SELECT 1 FROM issue_deadline d
                  WHERE d.issue_id = i.id AND d.workspace_id = i.workspace_id AND d.wakeup_id = w.id
              )
        ) AND NOT EXISTS (
            SELECT 1 FROM issue_wakeup w
            WHERE w.workspace_id = i.workspace_id AND w.issue_id = i.id AND w.enabled
              AND w.system_rule IS NULL AND w.kind <> 'at'
        ) AND NOT issue_has_open_blockers(i.workspace_id, i.id) THEN 'dated_check'
        ELSE ''
        END::text AS reason
    FROM issue i
    WHERE i.workspace_id = @workspace_id AND i.status = 'in_progress'
      AND NOT EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.issue_id = i.id
          AND t.status IN ('queued','deferred','dispatched','running','waiting_local_directory'))
      AND NOT EXISTS (SELECT 1 FROM comment c WHERE c.workspace_id = i.workspace_id AND c.issue_id = i.id
          AND c.question IS NOT NULL AND c.question_answered_at IS NULL AND c.deleted_at IS NULL)
)
SELECT id, episode, reason FROM candidates WHERE reason <> '' ORDER BY id;

-- name: ListAgentIdleIntakeCandidates :many
SELECT a.id AS agent_id, count(*) AS idle_count
FROM issue i
JOIN agent a ON a.workspace_id = i.workspace_id AND a.id = i.assignee_id
LEFT JOIN issue_status s ON s.workspace_id = i.workspace_id AND s.key = i.status
WHERE i.workspace_id = @workspace_id AND i.assignee_type = 'agent' AND a.archived_at IS NULL
  AND i.status NOT IN ('backlog','todo','done','cancelled')
  AND COALESCE(s.category, 'started') NOT IN ('unstarted','done','closed')
  AND i.priority IS DISTINCT FROM 'urgent'
  AND greatest(i.updated_at, i.last_activity_at) < @idle_before::timestamptz
  AND NOT EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.issue_id = i.id
      AND t.status IN ('queued','deferred','dispatched','running','waiting_local_directory'))
GROUP BY a.id
HAVING count(*) > @idle_threshold::bigint
ORDER BY a.id;
