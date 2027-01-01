-- name: CreatePersonalAccessToken :one
INSERT INTO personal_access_token (user_id, name, token_hash, token_prefix, expires_at, scopes, workspace_id)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetPersonalAccessTokenByHash :one
SELECT * FROM personal_access_token
WHERE token_hash = $1
  AND revoked = FALSE
  AND (expires_at IS NULL OR expires_at > now());

-- name: ListPersonalAccessTokensByUser :many
SELECT * FROM personal_access_token
WHERE user_id = $1
  AND revoked = FALSE
ORDER BY created_at DESC;

-- name: RevokePersonalAccessToken :one
UPDATE personal_access_token
SET revoked = TRUE
WHERE id = $1 AND user_id = $2
RETURNING token_hash;

-- name: UpdatePersonalAccessTokenLastUsed :exec
UPDATE personal_access_token
SET last_used_at = now()
WHERE id = $1
  AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute');

-- name: ExtendPersonalAccessTokenExpiry :one
-- In-place renew: only bumps expires_at when the token is still valid
-- (not revoked, not already expired) AND the existing expires_at is
-- still inside the renewal threshold ($3, e.g. now + 7d). Phrasing the
-- CAS this way — "is the row still renewable?" rather than "is the
-- requested new expiry larger than the current one?" — makes concurrent
-- renews idempotent: once writer A bumps expires_at past the threshold,
-- writer B's UPDATE matches zero rows (sqlc :one returns pgx.ErrNoRows,
-- which the caller treats as "already renewed"). A naive `expires_at <
-- $2` would still match because two callers race-computing
-- `$2 = now + 90d` produce strictly-different values and the second
-- one's $2 is always greater than the row A just wrote.
UPDATE personal_access_token
SET expires_at = sqlc.arg(new_expires_at)
WHERE id = sqlc.arg(id)
  AND revoked = FALSE
  AND expires_at IS NOT NULL
  AND expires_at > now()
  AND expires_at <= sqlc.arg(renew_threshold_at)
RETURNING expires_at;

-- name: ChangePersonalAccessTokenWorkspaceLimit :many
UPDATE personal_access_token
SET workspace_id = CASE WHEN sqlc.arg(undo)::boolean THEN NULL ELSE sqlc.arg(target_workspace)::uuid END,
    workspace_limit_undoable = NOT sqlc.arg(undo)
WHERE personal_access_token.user_id = sqlc.arg(owner_id)
  AND personal_access_token.id = ANY(sqlc.arg(token_ids)::uuid[])
  AND NOT revoked
  AND CASE WHEN sqlc.arg(undo)
      THEN workspace_limit_undoable AND personal_access_token.workspace_id = sqlc.arg(target_workspace)
      ELSE personal_access_token.workspace_id IS NULL END
RETURNING token_hash;

-- name: RecordPATRunCancellations :execrows
UPDATE personal_access_token
SET cancelled_run_times = ARRAY(
    SELECT stamp FROM unnest(cancelled_run_times) AS stamp
    WHERE stamp > statement_timestamp() - interval '10 minutes'
) || array_fill(statement_timestamp(), ARRAY[sqlc.arg(cancel_count)::integer])
WHERE id = sqlc.arg(token_id)::uuid
  AND NOT revoked
  AND cardinality(ARRAY(
      SELECT stamp FROM unnest(cancelled_run_times) AS stamp
      WHERE stamp > statement_timestamp() - interval '10 minutes'
  )) + sqlc.arg(cancel_count)::integer <= 3;
