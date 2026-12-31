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
