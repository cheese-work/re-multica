-- name: LockJobRoles :exec
-- Serialize edits and member revocations so assignment validation and the
-- empty-role report both see the previous writer's committed membership.
SELECT pg_advisory_xact_lock(hashtextextended('job-role/' || sqlc.arg(workspace_id)::uuid::text, 0));

-- name: ListJobRoles :many
SELECT r.id, r.key, r.name, COALESCE((
    SELECT jsonb_agg(jsonb_build_object('member_id', m.id, 'user_id', m.user_id, 'name', u.name,
        'source', h.source, 'backup', h.position = 0) ORDER BY h.position)
    FROM job_role_holder h JOIN member m ON m.id = h.member_id
    JOIN "user" u ON u.id = m.user_id
    WHERE h.role_id = r.id AND m.workspace_id = r.workspace_id
        AND m.role IN ('owner', 'admin', 'member')
), '[]'::jsonb)::jsonb AS holders
FROM job_role r
WHERE r.workspace_id = sqlc.arg(workspace_id)
    AND (sqlc.arg(key)::text = '' OR r.key = sqlc.arg(key))
ORDER BY r.key;

-- name: JobRoleFallbackOwner :one
SELECT m.id AS member_id, m.user_id, u.name FROM member m JOIN "user" u ON u.id = m.user_id
WHERE m.workspace_id = $1 AND m.role = 'owner' ORDER BY m.created_at, m.id LIMIT 1;

-- name: PutJobRole :one
WITH saved AS (
    INSERT INTO job_role (workspace_id, key, name)
    SELECT $1, $2, $3 WHERE EXISTS (SELECT 1 FROM workspace WHERE workspace.id = $1 FOR KEY SHARE)
    ON CONFLICT (workspace_id, key) DO UPDATE SET name = excluded.name
    RETURNING id
), cleared AS (
    DELETE FROM job_role_holder WHERE role_id IN (SELECT id FROM saved)
)
SELECT id FROM saved;

-- name: InsertJobRoleHolders :execrows
INSERT INTO job_role_holder (role_id, member_id, position, source)
SELECT sqlc.arg(role_id), m.id, CASE WHEN m.id = sqlc.narg(backup_id)::uuid THEN 0 ELSE requested.position END, 'manual'
FROM unnest(sqlc.arg(member_ids)::uuid[]) WITH ORDINALITY AS requested(id, position)
JOIN member m ON m.id = requested.id
WHERE m.workspace_id = sqlc.arg(workspace_id) AND m.role IN ('owner', 'admin', 'member')
ON CONFLICT DO NOTHING;

-- name: RemoveMemberFromJobRoles :many
WITH removed AS (
    DELETE FROM job_role_holder h USING job_role r
    WHERE r.workspace_id = sqlc.arg(workspace_id) AND h.role_id = r.id
        AND h.member_id = sqlc.arg(member_id)
    RETURNING h.role_id
)
SELECT r.key FROM removed JOIN job_role r ON r.id = removed.role_id
WHERE NOT EXISTS (SELECT 1 FROM job_role_holder h
    WHERE h.role_id = removed.role_id AND h.member_id <> sqlc.arg(member_id))
ORDER BY r.key;
