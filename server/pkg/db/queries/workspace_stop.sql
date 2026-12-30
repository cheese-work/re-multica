-- name: GetWorkspaceStop :one
SELECT stopped, stop_revision FROM workspace WHERE id = $1;

-- name: SetWorkspaceStop :one
UPDATE workspace
SET stopped = @stopped, stop_revision = stop_revision + 1
WHERE id = @id AND stop_revision = @stop_revision
RETURNING stop_revision;

-- name: ListWorkspaceStopRuns :many
SELECT sqlc.embed(t), sqlc.embed(a), COALESCE(i.title, cs.title, a.name)::text AS title
FROM agent a
JOIN agent_task_queue t ON t.agent_id = a.id
LEFT JOIN issue i ON i.id = t.issue_id AND i.workspace_id = a.workspace_id
LEFT JOIN chat_session cs ON cs.id = t.chat_session_id AND cs.creator_id = @viewer
WHERE a.workspace_id = @workspace
  AND t.status IN ('dispatched', 'waiting_local_directory', 'running')
  AND (i.id IS NOT NULL OR (t.issue_id IS NULL AND t.originator_user_id = @viewer
       AND (t.chat_session_id IS NULL OR cs.id IS NOT NULL)))
ORDER BY t.created_at, t.id;
