-- name: CreateConfirmedAnswer :exec
INSERT INTO confirmed_answer (workspace_id, scope_repo, scope_path, anchor_blob_sha, source_comment_id, content_md5)
VALUES (@workspace_id, @scope_repo, @scope_path, @anchor_blob_sha, @source_comment_id, md5(@content::text));

-- name: RevokeConfirmedAnswer :execrows
UPDATE confirmed_answer SET revoked_at = now()
WHERE workspace_id = @workspace_id AND source_comment_id = @source_comment_id AND revoked_at IS NULL;
