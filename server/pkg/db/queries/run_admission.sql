-- name: GetRunAdmissionFacts :one
-- Run admission inputs (RC-329). Counts run only for a gated workspace.
WITH t AS (
    SELECT i.id, i.workspace_id, i.status, i.updated_at, w.settings,
           jsonb_typeof(w.settings->'dispatch') = 'object' AS gated
    FROM issue i JOIN workspace w ON w.id = i.workspace_id WHERE i.id = sqlc.arg('issue_id')
)
SELECT t.settings,
    COALESCE(st.category, CASE WHEN t.status IN ('backlog', 'todo') THEN 'unstarted' END, '')::text AS status_category,
    (CASE WHEN t.gated THEN (SELECT count(*) FROM agent_task_queue q
        WHERE q.issue_id = t.id AND q.created_at > now() - interval '7 days') ELSE 0 END)::int AS runs_7d,
    (CASE WHEN t.gated THEN (SELECT max(q.completed_at) FROM agent_task_queue q
        WHERE q.issue_id = t.id AND q.agent_id = sqlc.arg('agent_id') AND q.status = 'completed') END)::timestamptz AS last_completed_at,
    (CASE WHEN t.gated THEN GREATEST(t.updated_at,
        (SELECT max(c.updated_at) FROM comment c WHERE c.issue_id = t.id)) END)::timestamptz AS last_input_at,
    (t.gated AND sqlc.arg('head_sha')::text <> '' AND EXISTS (SELECT 1 FROM agent_task_queue q
        WHERE q.issue_id = t.id AND q.agent_id = sqlc.arg('agent_id') AND q.status = 'completed'
          AND q.context->>'head_sha' = sqlc.arg('head_sha')::text))::boolean AS head_answered,
    (CASE WHEN t.gated THEN (SELECT count(*) FROM issue o
        LEFT JOIN issue_status os ON os.workspace_id = o.workspace_id AND os.key = o.status
        WHERE o.workspace_id = t.workspace_id AND o.assignee_type = 'agent' AND o.assignee_id = sqlc.arg('agent_id') AND o.id <> t.id
          AND COALESCE(os.category, CASE WHEN o.status IN ('in_progress', 'in_review', 'blocked') THEN 'started' END) = 'started'
    ) ELSE 0 END)::int AS owner_started
FROM t LEFT JOIN issue_status st ON st.workspace_id = t.workspace_id AND st.key = t.status;

-- name: GetNextTodoIssueForAgent :one
-- The agent's oldest todo issue with no live run in a gated workspace (RC-329).
SELECT i.* FROM issue i JOIN workspace w ON w.id = i.workspace_id
WHERE i.workspace_id = sqlc.arg('workspace_id') AND i.assignee_type = 'agent' AND i.assignee_id = sqlc.arg('agent_id')
  AND i.status = 'todo' AND jsonb_typeof(w.settings->'dispatch') = 'object'
  AND NOT EXISTS (SELECT 1 FROM agent_task_queue q WHERE q.issue_id = i.id AND q.status IN ('queued', 'dispatched', 'running'))
ORDER BY i.created_at, i.id LIMIT 1;
