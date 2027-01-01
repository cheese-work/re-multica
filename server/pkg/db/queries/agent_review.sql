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
WITH linked_issues AS (
    SELECT i.id, i.parent_issue_id
    FROM issue_pull_request l
    JOIN issue i ON i.id = l.issue_id AND i.workspace_id = $2
    WHERE l.pull_request_id = $1
), author_issues AS (
    SELECT id FROM linked_issues
    UNION
    SELECT p.id FROM linked_issues l
    JOIN issue p ON p.id = l.parent_issue_id AND p.workspace_id = $2
), names AS (
    SELECT input.commit_index, a.id,
        (sqlc.arg('authored_at')::timestamptz[])[input.commit_index::int] AS authored_at,
        (sqlc.arg('committed_at')::timestamptz[])[input.commit_index::int] AS committed_at,
        (a.name || ' (Multica)')::text AS canonical_author,
        count(*) OVER (PARTITION BY input.commit_index) AS matches
    FROM unnest(sqlc.arg('authors')::text[]) WITH ORDINALITY AS input(author, commit_index)
    JOIN agent a ON a.workspace_id = $2
        AND (input.author = a.name || ' (Multica)'
            OR (length(input.author) > length(a.name) + length(' () (Multica)')
                AND right(input.author, length(a.name) + length(' () (Multica)')) = ' (' || a.name || ') (Multica)'))
), linked_runs AS (
    SELECT n.commit_index, t.id AS task_id
    FROM names n
    JOIN agent_task_queue t ON t.agent_id = n.id
        AND t.issue_id IN (SELECT id FROM author_issues)
        -- Git records whole seconds. A start later within the same second may match.
        AND t.started_at IS NOT NULL
        AND t.started_at < n.committed_at + interval '1 second'
        AND (t.completed_at IS NULL OR t.completed_at >= n.authored_at)
    WHERE n.matches = 1 AND n.authored_at <= n.committed_at AND n.committed_at <= now()
), author_runs AS (
    SELECT commit_index, task_id FROM linked_runs
    UNION ALL
    -- An agent can commit from a run on another issue, such as a base merge.
    -- Keep every run of that agent covering the commit: an ambiguous commit
    -- gets more labs, never fewer.
    SELECT n.commit_index, t.id
    FROM names n
    JOIN agent_task_queue t ON t.agent_id = n.id
        AND t.started_at IS NOT NULL
        AND t.started_at < n.committed_at + interval '1 second'
        AND (t.completed_at IS NULL OR t.completed_at >= n.authored_at)
    WHERE n.matches = 1 AND n.authored_at <= n.committed_at AND n.committed_at <= now()
        AND NOT EXISTS (SELECT 1 FROM linked_runs l WHERE l.commit_index = n.commit_index)
)
SELECT DISTINCT n.commit_index::bigint AS commit_index, n.canonical_author,
    -- A non-running task with no end time cannot establish a lab.
    CASE WHEN t.completed_at IS NOT NULL OR t.status = 'running'
         THEN COALESCE(r.provider, '') ELSE '' END::text AS provider,
    COALESCE(receipt.receipt->>'model', '')::text AS model
FROM author_runs run
JOIN names n ON n.commit_index = run.commit_index
JOIN agent_task_queue t ON t.id = run.task_id
LEFT JOIN agent_runtime r ON r.id = t.runtime_id
LEFT JOIN task_context_receipt receipt ON receipt.task_id = t.id AND receipt.workspace_id = $2
WHERE n.matches = 1;

-- name: ListAgentReviewRetries :many
SELECT p.* FROM github_pull_request p
JOIN agent_review_pass r ON r.pull_request_id = p.id AND r.workspace_id = p.workspace_id
WHERE p.state = 'open' AND r.retry_at <= now()
ORDER BY r.retry_at, p.id LIMIT 50;
