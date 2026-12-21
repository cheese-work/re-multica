-- name: UpsertAgentReviewPass :one
-- One PASS per pull request: a newer PASS replaces the earlier one.
INSERT INTO agent_review_pass (
    workspace_id, pull_request_id, issue_id, task_id, reviewer_agent_id, reviewer_lab, head_sha, base_sha, labels
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, sqlc.arg('labels')::text[])
ON CONFLICT (workspace_id, pull_request_id) DO UPDATE SET
    issue_id = EXCLUDED.issue_id, task_id = EXCLUDED.task_id, reviewer_agent_id = EXCLUDED.reviewer_agent_id,
    reviewer_lab = EXCLUDED.reviewer_lab, head_sha = EXCLUDED.head_sha, base_sha = EXCLUDED.base_sha,
    labels = EXCLUDED.labels, created_at = now()
RETURNING *;

-- name: GetAgentReviewPass :one
SELECT * FROM agent_review_pass WHERE workspace_id = $1 AND pull_request_id = $2;

-- name: ListAgentProvidersByName :many
-- The runtime provider of each active workspace agent with one of these names.
SELECT a.name, r.provider FROM agent a
JOIN agent_runtime r ON r.id = a.runtime_id
WHERE a.workspace_id = $1 AND a.archived_at IS NULL AND a.name = ANY(sqlc.arg('names')::text[]);
