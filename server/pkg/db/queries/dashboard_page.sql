-- name: GetDashboardPage :one
SELECT id, workspace_id, page, source, surface, updated_by, updated_at
FROM dashboard_spec
WHERE page = 'workspace' AND workspace_id = $1;

-- name: UpsertDashboardPage :one
INSERT INTO dashboard_spec (workspace_id, page, source, surface, updated_by)
VALUES ($1, 'workspace', $2, $3, $4)
ON CONFLICT (workspace_id, page) DO UPDATE
SET (source, surface, updated_by, updated_at) =
    (excluded.source, excluded.surface, excluded.updated_by, statement_timestamp())
RETURNING id, workspace_id, page, source, surface, updated_by, updated_at;
