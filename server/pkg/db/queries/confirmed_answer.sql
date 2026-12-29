-- name: CreateConfirmedAnswer :exec
INSERT INTO confirmed_answer (workspace_id, scope_repo, scope_path, anchor_blob_sha, source_comment_id, content_md5)
VALUES (@workspace_id, @scope_repo, @scope_path, @anchor_blob_sha, @source_comment_id, md5(@content::text));

-- name: RevokeConfirmedAnswer :execrows
UPDATE confirmed_answer SET revoked_at = now()
WHERE workspace_id = @workspace_id AND source_comment_id = @source_comment_id AND revoked_at IS NULL;

-- name: DeleteConfirmedAnswer :exec
DELETE FROM confirmed_answer
WHERE workspace_id = @workspace_id AND source_comment_id = @source_comment_id;

-- name: ListConfirmedAnswersNamedIn :many
-- answer is empty once the row is revoked or its comment edited. project_id is
-- the source issue's, for the reader's access check. Older servers could keep
-- note-only replies. The structured answer must contain a choice or written answer.
SELECT ca.scope_repo, ca.scope_path, ca.anchor_blob_sha, ca.source_comment_id, i.project_id,
    (CASE WHEN ca.revoked_at IS NULL AND c.deleted_at IS NULL AND md5(c.content) = ca.content_md5
        THEN c.content ELSE '' END)::text AS answer
FROM confirmed_answer ca
JOIN comment c ON c.id = ca.source_comment_id AND c.workspace_id = ca.workspace_id
JOIN issue i ON i.id = c.issue_id AND i.workspace_id = ca.workspace_id
WHERE ca.workspace_id = @workspace_id AND strpos(@named::text, ca.scope_path) > 0
  AND c.question_answer->'answers'->0 IS NOT NULL
ORDER BY ca.created_at DESC
LIMIT 50;
