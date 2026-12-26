-- name: CreatePreviewProof :one
-- FOR KEY SHARE on the issue orders the write against its deletion (see
-- DeleteIssueDependents): a deleted issue yields no row.
INSERT INTO preview_proof (
    workspace_id, issue_id, pull_request_id, pull_request_url, head_sha,
    preview_url, steps, attachment_ids, writer_type, writer_id, task_id
)
SELECT issue.workspace_id, issue.id, sqlc.arg('pull_request_id')::uuid, sqlc.arg('pull_request_url'), sqlc.arg('head_sha'),
    sqlc.arg('preview_url'), sqlc.arg('steps'), sqlc.arg('attachment_ids')::uuid[], sqlc.arg('writer_type'), sqlc.arg('writer_id')::uuid, sqlc.narg('task_id')::uuid
FROM issue
WHERE issue.id = sqlc.arg('issue_id') AND issue.workspace_id = sqlc.arg('workspace_id')
FOR KEY SHARE OF issue
RETURNING *;

-- name: ListPreviewProofsByIssue :many
SELECT * FROM preview_proof
WHERE issue_id = $1 AND workspace_id = $2
ORDER BY created_at, id;
