-- name: WorkspaceFinishedRunCommentLock :one
SELECT COALESCE((SELECT settings @> '{"lock_finished_run_comments":true}'::jsonb
                 FROM workspace WHERE id = @workspace_id), false)::bool;

-- name: LockRunsForCommentMutation :exec
-- A claim can deliver a comment as part of the issue history. Hold the
-- active runs even if they did not carry this comment at the first read.
-- NOWAIT respects paths that lock a run before its issue.
WITH target AS MATERIALIZED (
    SELECT c.* FROM comment c
    WHERE c.id = sqlc.arg(comment_id) AND c.workspace_id = sqlc.arg(workspace_id)
), candidates AS (
    SELECT t.id FROM agent_task_queue t JOIN target c ON c.issue_id = t.issue_id
    WHERE t.status NOT IN ('completed', 'failed', 'cancelled')
    UNION
    SELECT COALESCE(posting_task_id, source_task_id) FROM target
    UNION
    SELECT s.task_id FROM task_supplement s
    JOIN target c ON c.id = s.comment_id AND c.workspace_id = s.workspace_id
)
SELECT t.id
FROM candidates JOIN agent_task_queue t ON t.id = candidates.id
ORDER BY t.id
FOR SHARE OF t NOWAIT;

-- name: ListCommentsLockedByFinishedRun :many
-- A fresh snapshot also sees acknowledgements that committed before the run
-- locks were acquired, including late acknowledgement for a terminal run.
SELECT c.id
FROM comment c
JOIN workspace w ON w.id = c.workspace_id
WHERE c.id = ANY(sqlc.arg(comment_ids)::uuid[]) AND w.id = sqlc.arg(workspace_id)
  AND w.settings @> '{"lock_finished_run_comments":true}'::jsonb
  AND c.deleted_at IS NULL
  AND EXISTS (
      SELECT 1 FROM agent_task_queue t
      WHERE t.id = COALESCE(c.posting_task_id, c.source_task_id)
        AND t.status IN ('completed', 'failed', 'cancelled')
      UNION ALL
      SELECT 1 FROM agent_task_queue t
      WHERE t.issue_id = c.issue_id
        AND t.status IN ('completed', 'failed', 'cancelled')
        AND (t.trigger_comment_id = c.id OR c.id = ANY(t.delivered_comment_ids))
      UNION ALL
      SELECT 1 FROM task_supplement s JOIN agent_task_queue t ON t.id = s.task_id
      WHERE s.comment_id = c.id AND s.workspace_id = w.id AND s.status = 'delivered'
        AND t.status IN ('completed', 'failed', 'cancelled')
  );
