-- name: GetDashboardPage :one
SELECT * FROM dashboard_spec WHERE workspace_id = @workspace_id AND page = 'workspace';

-- name: UpsertDashboardPage :one
INSERT INTO dashboard_spec (workspace_id, page, source, surface, updated_by)
VALUES (@workspace_id, 'workspace', @source, @surface, @updated_by)
ON CONFLICT (workspace_id, page) WHERE page IS NOT NULL DO UPDATE
SET source = EXCLUDED.source, surface = EXCLUDED.surface, updated_by = EXCLUDED.updated_by, updated_at = now()
RETURNING *;
