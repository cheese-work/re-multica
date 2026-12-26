-- name: GetDashboardPage :one
SELECT * FROM dashboard_page WHERE workspace_id = @workspace_id;

-- name: UpsertDashboardPage :one
INSERT INTO dashboard_page (workspace_id, source, surface, updated_by)
VALUES (@workspace_id, @source, @surface, @updated_by)
ON CONFLICT (workspace_id) DO UPDATE
SET source = EXCLUDED.source, surface = EXCLUDED.surface, updated_by = EXCLUDED.updated_by, updated_at = now()
RETURNING *;
