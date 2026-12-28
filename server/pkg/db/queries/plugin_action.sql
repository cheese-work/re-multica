-- name: ListPluginActionIssues :many
-- Stable number-descending keyset pagination gives a scheduler a deterministic
-- candidate page even when positions or timestamps change concurrently.
-- status filtering takes pre-expanded concrete keys (issuestatus.ExpandCategories)
-- so built-in statuses match in workspaces whose catalog seed has not landed,
-- and the (workspace_id, status) index stays usable (MUL-6243).
WITH visible AS (
SELECT i.*, s.category AS status_category,
 count(t.id) FILTER (WHERE t.status IN ('queued','dispatched','running','waiting_local_directory','deferred'))::int AS active_task_count
FROM issue i
LEFT JOIN issue_status s
  ON s.workspace_id = i.workspace_id AND s.key = i.status
LEFT JOIN agent_task_queue t ON t.issue_id = i.id
WHERE i.workspace_id = sqlc.arg('workspace_id')::uuid
  AND (sqlc.narg('issue_scope')::uuid IS NULL OR i.id = sqlc.narg('issue_scope')::uuid)
  AND (sqlc.narg('status')::text IS NULL OR i.status = sqlc.narg('status')::text)
  AND (sqlc.narg('status_keys')::text[] IS NULL OR i.status = ANY(sqlc.narg('status_keys')::text[]))
  AND (sqlc.narg('project_id')::uuid IS NULL OR i.project_id = sqlc.narg('project_id')::uuid)
  AND (sqlc.narg('assignee_id')::uuid IS NULL OR i.assignee_id = sqlc.narg('assignee_id')::uuid)
  AND (
    sqlc.narg('has_active_tasks')::boolean IS NULL
    OR (
      EXISTS (
        SELECT 1 FROM agent_task_queue active
        WHERE active.issue_id = i.id
          AND active.status IN ('queued', 'dispatched', 'running',
                                'waiting_local_directory', 'deferred')
      ) = sqlc.narg('has_active_tasks')::boolean
    )
  )
  AND NOT (COALESCE(i.project_id,'00000000-0000-0000-0000-000000000000'::uuid) = ANY(COALESCE(sqlc.arg('hidden_project_ids')::uuid[],'{}'::uuid[])))
GROUP BY i.id, s.category
 )
SELECT sqlc.embed(i), v.status_category, v.active_task_count, (SELECT count(*) FROM visible)::bigint AS total
FROM visible v JOIN issue i ON i.id=v.id
WHERE (sqlc.narg('cursor_number')::int IS NULL OR i.number < sqlc.narg('cursor_number')::int)
ORDER BY i.number DESC LIMIT sqlc.arg('limit')::int;

-- name: ListPluginActionDocs :many
WITH visible AS (
 SELECT d.* FROM doc d WHERE d.workspace_id = sqlc.arg('workspace_id')::uuid
 AND (d.visibility = 'workspace' OR (d.visibility = 'project' AND d.project_id = ANY(sqlc.arg('project_ids')::uuid[])) OR (d.visibility = 'private' AND
   (d.id = ANY(sqlc.arg('granted_doc_ids')::uuid[]) OR d.owner_id = sqlc.narg('owner_id')::uuid)))
 AND (sqlc.narg('doc_id')::uuid IS NULL OR d.id = sqlc.narg('doc_id')::uuid)
)
SELECT sqlc.embed(d), (SELECT count(*) FROM visible)::bigint AS total
FROM visible v JOIN doc d ON d.id = v.id
WHERE (sqlc.narg('cursor_id')::uuid IS NULL OR d.id > sqlc.narg('cursor_id')::uuid)
ORDER BY d.id LIMIT sqlc.arg('limit')::int;
