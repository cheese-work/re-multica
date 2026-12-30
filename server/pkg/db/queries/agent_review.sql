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
WITH names AS (
    SELECT input.author, a.id, (a.name || ' (Multica)')::text AS canonical_author,
        count(*) OVER (PARTITION BY input.author) AS matches
    FROM (SELECT DISTINCT unnest(sqlc.arg('authors')::text[]) AS author) input
    JOIN agent a ON a.workspace_id = $2
        AND (input.author = a.name || ' (Multica)'
            OR (length(input.author) > length(a.name) + length(' () (Multica)')
                AND right(input.author, length(a.name) + length(' () (Multica)')) = ' (' || a.name || ') (Multica)'))
)
SELECT DISTINCT n.author::text AS author, n.canonical_author, COALESCE(r.provider, '')::text AS provider
FROM names n
JOIN agent_task_queue t ON t.agent_id = n.id AND t.started_at IS NOT NULL
JOIN issue_pull_request l ON l.issue_id = t.issue_id AND l.pull_request_id = $1
LEFT JOIN agent_runtime r ON r.id = t.runtime_id
WHERE n.matches = 1;

-- name: ListAgentReviewRetries :many
SELECT p.* FROM github_pull_request p
JOIN agent_review_pass r ON r.pull_request_id = p.id AND r.workspace_id = p.workspace_id
WHERE p.state = 'open' AND r.retry_at <= now()
ORDER BY r.retry_at, p.id LIMIT 50;
