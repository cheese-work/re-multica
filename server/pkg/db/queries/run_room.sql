-- name: GetRunRoomAuditScope :one
SELECT t.run_project_id, t.run_project_resolved,
       COALESCE(source.visibility, '') AS source_visibility,
       COALESCE(target.visibility, '') AS target_visibility
FROM agent_task_queue t
JOIN agent a ON a.id = t.agent_id
LEFT JOIN project source ON source.id = t.run_project_id AND source.workspace_id = a.workspace_id
LEFT JOIN project target ON target.id = sqlc.narg(target_project_id)::uuid AND target.workspace_id = a.workspace_id
WHERE t.id = sqlc.arg(task_id) AND a.workspace_id = sqlc.arg(workspace_id);
