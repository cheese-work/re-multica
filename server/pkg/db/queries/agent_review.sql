-- name: UpsertAgentReviewPass :one
INSERT INTO agent_review_pass (
    workspace_id, pull_request_id, issue_id, task_id, reviewer_agent_id, reviewer_lab, head_sha, base_sha, labels
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, sqlc.arg('labels')::text[])
ON CONFLICT (workspace_id, pull_request_id) DO UPDATE SET (issue_id, task_id, reviewer_agent_id, reviewer_lab, head_sha, base_sha, labels,
    retry_at, created_at) = (EXCLUDED.issue_id, EXCLUDED.task_id, EXCLUDED.reviewer_agent_id, EXCLUDED.reviewer_lab,
    EXCLUDED.head_sha, EXCLUDED.base_sha, EXCLUDED.labels, NULL, now())
RETURNING *;

-- name: GetAgentReviewPass :one
SELECT * FROM agent_review_pass WHERE workspace_id = $1 AND pull_request_id = $2;

-- name: DeleteAgentReviewPass :exec
DELETE FROM agent_review_pass WHERE workspace_id = $1 AND pull_request_id = $2;

-- name: SetAgentReviewPassRetry :exec
UPDATE agent_review_pass SET retry_at = sqlc.narg('retry_at') WHERE workspace_id = $1 AND pull_request_id = $2;

-- name: ListDueAgentReviewPullRequests :many
SELECT sqlc.embed(p) FROM agent_review_pass a JOIN github_pull_request p ON p.id = a.pull_request_id
WHERE a.retry_at <= sqlc.arg('now') ORDER BY a.retry_at LIMIT 50;

-- name: ListPullRequestAuthorProviders :many
SELECT DISTINCT (a.name || ' (Multica)')::text AS author, r.provider FROM issue_pull_request l
JOIN agent_task_queue t ON t.issue_id = l.issue_id
JOIN agent a ON a.id = t.agent_id
JOIN agent_runtime r ON r.id = t.runtime_id
WHERE l.pull_request_id = $1 AND a.workspace_id = $2 AND a.name || ' (Multica)' = ANY(sqlc.arg('authors')::text[]);
