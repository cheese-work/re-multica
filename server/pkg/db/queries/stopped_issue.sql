-- Stopped-issue check (RC-494): an issue in progress or awaiting a decision that nothing will move.

-- name: ListStoppedIssueCheckWorkspaces :many
-- Workspaces that turned the check on, plus those still holding its mark so
-- turning it off removes the mark.
SELECT w.id, w.settings FROM workspace w
WHERE w.settings->'stopped_issue_check' = 'true'::jsonb
   OR EXISTS (SELECT 1 FROM issue_label l
              WHERE l.workspace_id = w.id AND l.resource_type = 'issue' AND l.name = @label_name::text);

-- name: ListStoppedIssues :many
-- In progress or Cheese Decision, quiet since quiet_since, with no unfinished run, no open blocker,
-- and no open question card. An agent issue whose latest run was cancelled
-- skips the quiet window and gets marked instead of restarted. The service
-- evaluates armed wakeups. Like
-- ListStrandedWaitIssues, but quiet is read from updated_at because attaching
-- the mark bumps last_activity_at. A member assignee is a person
-- the issue waits on. signalled: the latest run is already this check's, or it
-- ran the check within the past day. Automatic retries are skipped there: they
-- continue a run and do not carry its note. An answered or dismissed decision
-- card ends a wait, so only signals since that card closed count.
SELECT i.id, i.status, i.assignee_type, i.assignee_id,
    COALESCE(latest.status = 'cancelled', false)::bool AS cancelled_run,
    (COALESCE((SELECT starts_with(t.handoff_note, @note_prefix::text) FROM agent_task_queue t
               WHERE t.issue_id = i.id AND t.retry_of_task_id IS NULL
                 AND t.created_at >= COALESCE(decision.closed_at, '-infinity'::timestamptz)
               ORDER BY t.created_at DESC, t.id DESC LIMIT 1), false)
     OR EXISTS (SELECT 1 FROM agent_task_queue t
                WHERE t.issue_id = i.id AND t.created_at > now() - interval '24 hours'
                  AND t.created_at >= COALESCE(decision.closed_at, '-infinity'::timestamptz)
                  AND starts_with(t.handoff_note, @note_prefix::text)))::bool AS signalled
FROM issue i
LEFT JOIN LATERAL (
    SELECT max(c.question_answered_at) AS closed_at
    FROM comment c
    WHERE i.status = 'cheese_decision' AND c.issue_id = i.id AND c.workspace_id = i.workspace_id
      AND c.question IS NOT NULL AND c.deleted_at IS NULL
) decision ON true
LEFT JOIN LATERAL (
    SELECT t.status FROM agent_task_queue t
    WHERE t.issue_id = i.id
    ORDER BY t.created_at DESC, t.id DESC LIMIT 1
) latest ON i.status = 'in_progress' AND i.assignee_type = 'agent' AND i.assignee_id IS NOT NULL
WHERE i.workspace_id = @workspace_id
  AND i.status IN ('in_progress', 'cheese_decision')
  AND i.triage_state IS NULL
  AND i.assignee_type IS DISTINCT FROM 'member'
  AND NOT EXISTS (SELECT 1 FROM agent_task_queue t
                  WHERE t.issue_id = i.id
                    AND t.status IN ('queued', 'deferred', 'dispatched', 'running', 'waiting_local_directory'))
  AND (latest.status = 'cancelled' OR (
      i.updated_at < @quiet_since::timestamptz
      AND NOT EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.issue_id = i.id
          AND (t.created_at >= @quiet_since::timestamptz OR t.completed_at >= @quiet_since::timestamptz))))
  AND NOT issue_has_open_blockers(i.workspace_id, i.id)
  AND NOT EXISTS (SELECT 1 FROM comment c
                  WHERE c.issue_id = i.id AND c.workspace_id = i.workspace_id AND c.deleted_at IS NULL
                    AND ((latest.status IS DISTINCT FROM 'cancelled'
                          AND GREATEST(c.created_at, c.question_answered_at) >= @quiet_since::timestamptz)
                         OR (c.question IS NOT NULL AND c.question_answered_at IS NULL)))
ORDER BY i.id;

-- name: ListIssueIDsByLabel :many
SELECT il.issue_id FROM issue_to_label il
JOIN issue i ON i.id = il.issue_id
WHERE il.label_id = @label_id AND i.workspace_id = @workspace_id;
