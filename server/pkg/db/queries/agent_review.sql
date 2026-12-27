-- name: UpsertAgentReviewPass :one
INSERT INTO agent_review_pass (
    workspace_id, pull_request_id, issue_id, task_id, reviewer_agent_id, reviewer_lab, head_sha, base_sha, labels, clean_session_reason
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, sqlc.arg('labels')::text[], sqlc.arg('clean_session_reason'))
ON CONFLICT (workspace_id, pull_request_id) DO UPDATE SET (issue_id, task_id, reviewer_agent_id, reviewer_lab, head_sha, base_sha, labels,
    created_at, retry_at, clean_session_reason) = (EXCLUDED.issue_id, EXCLUDED.task_id, EXCLUDED.reviewer_agent_id, EXCLUDED.reviewer_lab,
    EXCLUDED.head_sha, EXCLUDED.base_sha, EXCLUDED.labels, now(), now(), EXCLUDED.clean_session_reason),
    -- A new PASS is posted afresh, even if the last status looked the same.
    last_status_key = '', retry_attempts = 0, generation = agent_review_pass.generation + 1
RETURNING *;

-- name: GetAgentReviewPass :one
SELECT * FROM agent_review_pass WHERE workspace_id = $1 AND pull_request_id = $2;

-- name: DeleteAgentReviewPass :exec
DELETE FROM agent_review_pass WHERE workspace_id = $1 AND pull_request_id = $2;

-- name: ListPullRequestAuthorProviders :many
SELECT DISTINCT (a.name || ' (Multica)')::text AS author, COALESCE(r.provider, '')::text AS provider FROM issue_pull_request l
JOIN agent_task_queue t ON t.issue_id = l.issue_id
JOIN agent a ON a.id = t.agent_id
LEFT JOIN agent_runtime r ON r.id = t.runtime_id
WHERE t.started_at IS NOT NULL AND l.pull_request_id = $1 AND a.workspace_id = $2 AND a.name || ' (Multica)' = ANY(sqlc.arg('authors')::text[]);

-- name: ListAgentReviewRetries :many
SELECT p.* FROM github_pull_request p
JOIN agent_review_pass r ON r.pull_request_id = p.id AND r.workspace_id = p.workspace_id
WHERE p.state = 'open' AND r.retry_at <= now()
ORDER BY r.retry_at, p.id LIMIT 50;
