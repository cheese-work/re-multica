-- name: SetIssueProviderRefusal :exec
INSERT INTO issue_provider_refusal (issue_id, task_id)
SELECT id, @task_id FROM issue WHERE id = @issue_id
ON CONFLICT (issue_id) DO UPDATE SET task_id = EXCLUDED.task_id, released_at = NULL;

-- name: GetIssueProviderRefusal :one
SELECT task_id FROM issue_provider_refusal WHERE issue_id = $1 AND released_at IS NULL;

-- name: ReleaseIssueProviderRefusal :execrows
UPDATE issue_provider_refusal SET released_at = statement_timestamp()
WHERE issue_id = @issue_id AND task_id = @task_id AND released_at IS NULL;

-- name: TaskBlockedByIssueProviderRefusal :one
SELECT EXISTS (
    SELECT 1 FROM issue_provider_refusal
    WHERE issue_id = sqlc.narg(issue_id)
      AND (released_at IS NULL OR released_at >= @task_created_at)
);

-- name: RecentProviderRefusalCount :one
SELECT count(*)::int FROM agent_task_queue t JOIN agent a ON a.id = t.agent_id
WHERE a.workspace_id = $1 AND t.status = 'failed'
  AND t.failure_reason = 'agent_error.provider_content_filter'
  AND t.started_at IS NOT NULL
  AND (starts_with(t.error, 'Provider policy blocked this run. Contact your workspace administrator with run ID ')
       OR starts_with(lower(t.error), 'claude ended the turn with stop_reason=refusal'))
  AND t.completed_at >= statement_timestamp() - interval '24 hours';

-- name: HasRecentProviderRefusalNotice :one
SELECT EXISTS (SELECT 1 FROM inbox_item
WHERE workspace_id = $1 AND details @> '{"provider_safety_refusal":true}'
  AND created_at >= statement_timestamp() - interval '24 hours');

-- name: ListProviderRefusalNoticeOwners :many
SELECT user_id FROM member WHERE workspace_id = $1 AND role = 'owner';
