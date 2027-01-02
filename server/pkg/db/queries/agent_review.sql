-- name: UpsertAgentReviewPass :one
INSERT INTO agent_review_pass (
    workspace_id, pull_request_id, issue_id, task_id, reviewer_agent_id, reviewer_lab, head_sha, base_sha, labels, clean_session_reason, base_ref
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, sqlc.arg('labels')::text[], sqlc.arg('clean_session_reason'), sqlc.arg('base_ref'))
ON CONFLICT (workspace_id, pull_request_id) DO UPDATE SET (issue_id, task_id, reviewer_agent_id, reviewer_lab, head_sha, base_sha, labels,
    created_at, retry_at, clean_session_reason, base_ref) = (EXCLUDED.issue_id, EXCLUDED.task_id, EXCLUDED.reviewer_agent_id, EXCLUDED.reviewer_lab,
    EXCLUDED.head_sha, EXCLUDED.base_sha, EXCLUDED.labels, now(), now(), EXCLUDED.clean_session_reason, EXCLUDED.base_ref),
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
), candidates AS (
    SELECT n.commit_index, n.canonical_author, t.id, t.runtime_id,
        COALESCE(t.issue_id IN (SELECT id FROM author_issues), false) AS linked,
        t.completed_at IS NOT NULL OR t.status = 'running' AS established,
        bool_or(t.issue_id IN (SELECT id FROM author_issues)) OVER same_commit AS has_linked,
        bool_or(t.started_at < n.authored_at + interval '1 second') OVER same_commit AS covers_author_time,
        bool_or(t.completed_at IS NULL OR t.completed_at >= n.committed_at) OVER same_commit AS covers_commit_time
    FROM names n
    JOIN agent_task_queue t ON t.agent_id = n.id
        -- Git records whole seconds. A start later within the same second may match.
        AND t.started_at < n.committed_at + interval '1 second'
        AND (t.completed_at IS NULL OR t.completed_at >= n.authored_at)
    LEFT JOIN issue run_issue ON run_issue.id = t.issue_id AND run_issue.workspace_id = $2
    WHERE n.matches = 1 AND n.authored_at <= n.committed_at AND n.committed_at <= now()
        AND (t.issue_id IS NULL OR run_issue.id IS NOT NULL)
    WINDOW same_commit AS (PARTITION BY n.commit_index)
)
SELECT DISTINCT c.commit_index::bigint AS commit_index, c.canonical_author,
    -- A non-running task with no end time cannot establish a lab.
    CASE WHEN c.established THEN COALESCE(r.provider, '') ELSE '' END::text AS provider,
    CASE WHEN c.linked THEN COALESCE(receipt.receipt->>'model', '') ELSE '' END::text AS model,
    (NOT c.linked)::bool AS workspace_fallback
FROM candidates c
LEFT JOIN agent_runtime r ON r.id = c.runtime_id AND r.workspace_id = $2
LEFT JOIN task_context_receipt receipt ON c.linked AND receipt.task_id = c.id AND receipt.workspace_id = $2
-- When no linked run matches, retain every overlapping run so an amend,
-- cherry-pick or rebase cannot hide conflicting author-time evidence.
WHERE c.linked OR (c.has_linked IS NOT TRUE AND c.covers_author_time AND c.covers_commit_time);

-- name: ListAgentReviewRetries :many
SELECT p.* FROM github_pull_request p
JOIN agent_review_pass r ON r.pull_request_id = p.id AND r.workspace_id = p.workspace_id
WHERE p.state = 'open' AND r.retry_at <= now()
ORDER BY r.retry_at, p.id LIMIT 50;

-- name: UpsertAgentReviewVerdict :exec
INSERT INTO agent_review_verdict (
    workspace_id, pull_request_id, reviewed_at, changes_head_sha, reviewer_provider, reviewer_model
) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (workspace_id, pull_request_id) DO UPDATE
SET (reviewed_at, changes_head_sha, reviewer_provider, reviewer_model) =
    (EXCLUDED.reviewed_at, EXCLUDED.changes_head_sha, EXCLUDED.reviewer_provider, EXCLUDED.reviewer_model);

-- name: GetRecordedAgentReview :one
SELECT sqlc.embed(p),
    COALESCE(NULLIF(v.changes_head_sha, ''), p.head_sha)::text AS verdict_head_sha,
    CASE WHEN v.changes_head_sha <> '' THEN 'CHANGES' ELSE 'PASS' END::text AS verdict,
    COALESCE(v.reviewer_provider, '')::text AS reviewer_provider,
    COALESCE(v.reviewer_model, '')::text AS reviewer_model
FROM agent_review_pass p
LEFT JOIN agent_review_verdict v ON v.workspace_id = p.workspace_id AND v.pull_request_id = p.pull_request_id AND v.reviewed_at = p.created_at
WHERE p.workspace_id = $1 AND p.pull_request_id = $2;
