-- name: CreateConfirmedAnswer :exec
INSERT INTO confirmed_answer (workspace_id, scope_repo, scope_path, anchor_blob_sha, source_comment_id, content_md5)
VALUES (@workspace_id, @scope_repo, @scope_path, @anchor_blob_sha, @source_comment_id, md5(@content::text));

-- name: RevokeConfirmedAnswer :execrows
UPDATE confirmed_answer SET revoked_at = now()
WHERE workspace_id = @workspace_id AND source_comment_id = @source_comment_id AND revoked_at IS NULL;

-- name: ListConfirmedAnswersNamedIn :many
-- answer is empty once the row is revoked or its comment deleted or edited.
SELECT ca.scope_repo, ca.scope_path, ca.anchor_blob_sha, ca.source_comment_id,
    (CASE WHEN ca.revoked_at IS NULL AND c.deleted_at IS NULL AND md5(c.content) = ca.content_md5
        THEN c.content ELSE '' END)::text AS answer
FROM confirmed_answer ca
LEFT JOIN comment c ON c.id = ca.source_comment_id AND c.workspace_id = ca.workspace_id
WHERE ca.workspace_id = @workspace_id AND strpos(@named::text, ca.scope_path) > 0
ORDER BY ca.created_at DESC
LIMIT 50;
