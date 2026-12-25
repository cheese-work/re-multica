-- name: ListNeedsYou :many
-- The viewer's open gates (RC-605), read from the gates themselves and never
-- from inbox_item, so archiving a notification cannot hide one. A gate is an
-- unanswered agent question, or the review PASS of a pull request that is
-- still open. It is the viewer's when they created, are assigned or subscribe
-- to its issue. Issues in a done or closed status category have none.
WITH gate AS (
    SELECT 'question'::text AS kind, c.id AS source_id, c.issue_id, c.created_at,
           ''::text AS reviewed_sha, ''::text AS head_sha, ''::text AS reviewer_lab, ''::text AS evidence_url,
           COALESCE(c.question->'questions'->0->>'question', '')::text AS summary
    FROM comment c
    WHERE c.workspace_id = sqlc.arg('workspace_id') AND c.question IS NOT NULL
      AND c.question_answered_at IS NULL AND c.deleted_at IS NULL
    UNION ALL
    SELECT 'review', p.pull_request_id, p.issue_id, p.created_at,
           p.head_sha, pr.head_sha, p.reviewer_lab, pr.html_url, pr.title
    FROM agent_review_pass p
    JOIN github_pull_request pr ON pr.id = p.pull_request_id AND pr.workspace_id = p.workspace_id
    WHERE p.workspace_id = sqlc.arg('workspace_id') AND pr.state IN ('open', 'draft')
      AND EXISTS (SELECT 1 FROM issue_pull_request l WHERE l.issue_id = p.issue_id AND l.pull_request_id = p.pull_request_id)
)
SELECT g.kind, g.source_id, g.issue_id, g.created_at, g.reviewed_sha, g.head_sha, g.reviewer_lab,
       g.evidence_url, g.summary, i.number AS issue_number, i.title AS issue_title,
       parent.id AS parent_id, parent.number AS parent_number, parent.title AS parent_title
FROM gate g
JOIN issue i ON i.id = g.issue_id AND i.workspace_id = sqlc.arg('workspace_id')
LEFT JOIN issue parent ON parent.id = i.parent_issue_id AND parent.workspace_id = i.workspace_id
    AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT (COALESCE(parent.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])))
WHERE (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT (COALESCE(i.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])))
  -- Built-in and custom terminal statuses alike, by category.
  AND issue_effective_status(i.workspace_id, i.status) NOT IN ('done', 'cancelled')
  AND ((i.creator_type = 'member' AND i.creator_id = sqlc.arg('user_id'))
    OR (i.assignee_type = 'member' AND i.assignee_id = sqlc.arg('user_id'))
    OR EXISTS (SELECT 1 FROM issue_subscriber s WHERE s.issue_id = i.id AND s.user_type = 'member'
        AND s.user_id = sqlc.arg('user_id') AND s.unsubscribed_at IS NULL))
ORDER BY g.created_at, g.source_id
LIMIT 200;
