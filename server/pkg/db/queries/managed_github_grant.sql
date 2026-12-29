-- name: ReserveManagedGitHubGrant :one
-- Take the locks in the reservation statement, before calling GitHub. An
-- access change either marks this reservation or prevents it from being made.
WITH locked_members AS MATERIALIZED (
    SELECT user_id FROM member
    WHERE workspace_id = sqlc.arg('workspace_id')::uuid AND user_id = ANY(sqlc.arg('principals')::uuid[])
    FOR SHARE NOWAIT
), locked_project_members AS MATERIALIZED (
    SELECT user_id FROM project_member
    WHERE project_id = sqlc.narg('project_id')::uuid AND user_id = ANY(sqlc.arg('principals')::uuid[])
    FOR KEY SHARE NOWAIT
)
INSERT INTO managed_github_grant (workspace_id, project_id, runtime_id, agent_id, task_id, principals)
SELECT workspace.id, sqlc.narg('project_id'), agent_runtime.id, agent.id, sqlc.arg('task_id'), sqlc.arg('principals')
FROM workspace
JOIN agent ON agent.id = sqlc.arg('agent_id') AND agent.workspace_id = workspace.id
JOIN agent_runtime ON agent_runtime.id = sqlc.arg('runtime_id') AND agent_runtime.workspace_id = workspace.id
WHERE workspace.id = sqlc.arg('workspace_id')
  AND sqlc.arg('required_members')::uuid[] <@ ARRAY(SELECT user_id FROM locked_members)
  AND (sqlc.narg('project_id')::uuid IS NULL OR EXISTS (
      SELECT 1 FROM project WHERE id = sqlc.narg('project_id') AND project.workspace_id = workspace.id FOR SHARE NOWAIT
  ))
  AND (SELECT count(*) FROM locked_project_members) = (
      SELECT count(*) FROM project_member
      WHERE project_id = sqlc.narg('project_id') AND user_id = ANY(sqlc.arg('principals')::uuid[])
  )
FOR KEY SHARE OF workspace NOWAIT
FOR SHARE OF agent, agent_runtime NOWAIT
RETURNING managed_github_grant.id;

-- name: SealManagedGitHubGrant :one
UPDATE managed_github_grant SET sealed_token = $2, expires_at = $3
WHERE id = $1 RETURNING pending_revoke;

-- name: MarkManagedGitHubGrantForRevocation :exec
UPDATE managed_github_grant SET pending_revoke = true WHERE id = $1;

-- name: MarkUserManagedGitHubGrantsForRevocation :exec
UPDATE managed_github_grant SET pending_revoke = true
WHERE workspace_id = sqlc.arg('workspace_id') AND sqlc.arg('user_id')::uuid = ANY(principals)
  AND NOT pending_revoke;

-- name: DeleteManagedGitHubGrant :exec
DELETE FROM managed_github_grant WHERE id = $1;

-- name: ClaimManagedGitHubRevocationNotice :one
-- Take the workspace fence before the grant lock, in the same order as
-- workspace deletion. Commit the claim together with the inbox items.
WITH workspace_lock AS MATERIALIZED (
    SELECT id FROM workspace WHERE id = sqlc.arg('workspace_id')::uuid FOR KEY SHARE
)
UPDATE managed_github_grant SET revocation_notified = true
FROM workspace_lock
WHERE managed_github_grant.id = sqlc.arg('grant_id')
  AND managed_github_grant.workspace_id = workspace_lock.id
  AND NOT revocation_notified
RETURNING managed_github_grant.id;

-- name: DeleteExpiredManagedGitHubGrants :exec
DELETE FROM managed_github_grant WHERE id IN (
    SELECT id FROM managed_github_grant WHERE expires_at <= now()
    ORDER BY expires_at LIMIT 1000 FOR UPDATE SKIP LOCKED
);

-- name: ClaimNextManagedGitHubGrantRevocation :one
UPDATE managed_github_grant SET next_attempt_at = now() + interval '1 minute'
WHERE id = (
    SELECT id FROM managed_github_grant
    WHERE pending_revoke AND sealed_token IS NOT NULL
      AND expires_at > now() AND next_attempt_at <= now()
    ORDER BY next_attempt_at LIMIT 1 FOR UPDATE SKIP LOCKED
)
RETURNING id, workspace_id, sealed_token;
