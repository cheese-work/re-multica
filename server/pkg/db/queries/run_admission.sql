-- name: GetRunAdmissionFacts :one
-- Run admission inputs (RC-329). Counts run only for a gated workspace.
WITH t AS (
    SELECT i.*, w.settings, COALESCE(jsonb_typeof(w.settings->'dispatch') = 'object', false) AS gated
    FROM issue i JOIN workspace w ON w.id = i.workspace_id WHERE i.id = sqlc.arg('issue_id')
), last_run AS (
    SELECT q.context FROM agent_task_queue q, t
    WHERE t.gated AND q.issue_id = t.id AND q.agent_id = sqlc.arg('agent_id') AND q.status = 'completed'
    ORDER BY q.completed_at DESC LIMIT 1
)
SELECT t.settings, t.gated::boolean AS gated,
    COALESCE(st.category, CASE WHEN t.status IN ('backlog', 'todo') THEN 'unstarted' END, '')::text AS status_category,
    (CASE WHEN t.gated THEN (SELECT count(*) FROM agent_task_queue q
        WHERE q.issue_id = t.id AND q.created_at > now() - interval '7 days') ELSE 0 END)::int AS runs_7d,
    -- What a run reads: the issue, other actors' comments and the trigger's instruction.
    (CASE WHEN t.gated THEN md5(concat_ws(E'\x1f', t.title, t.description, t.status, t.priority, t.assignee_type, t.assignee_id,
        sqlc.arg('instruction')::text, (SELECT string_agg(c.id::text || '@' || c.updated_at::text, ',' ORDER BY c.id) FROM comment c
        WHERE c.issue_id = t.id AND NOT (c.author_type = 'agent' AND c.author_id = sqlc.arg('agent_id'))))) ELSE '' END)::text AS input_fingerprint,
    COALESCE((SELECT context->>'input_fingerprint' FROM last_run), '')::text AS last_fingerprint,
    -- Answered: a completed run of this agent on the head that posted a comment.
    (t.gated AND sqlc.arg('head_sha')::text <> '' AND EXISTS (SELECT 1 FROM agent_task_queue q JOIN comment c ON c.source_task_id = q.id
        WHERE q.issue_id = t.id AND q.agent_id = sqlc.arg('agent_id') AND q.status = 'completed'
          AND q.context->>'head_sha' = sqlc.arg('head_sha')::text))::boolean AS head_answered,
    (CASE WHEN t.gated THEN (SELECT count(*) FROM issue o
        LEFT JOIN issue_status os ON os.workspace_id = o.workspace_id AND os.key = o.status
        WHERE o.workspace_id = t.workspace_id AND o.assignee_type = 'agent' AND o.assignee_id = sqlc.arg('agent_id') AND o.id <> t.id
          AND COALESCE(os.category, CASE WHEN o.status IN ('in_progress', 'in_review', 'blocked') THEN 'started' END) = 'started'
    ) ELSE 0 END)::int AS owner_started
FROM t LEFT JOIN issue_status st ON st.workspace_id = t.workspace_id AND st.key = t.status;

-- name: LockRunAdmission :exec
-- Serializes admission and insert per issue (run cap), then per agent (WIP).
SELECT pg_advisory_xact_lock(hashtextextended('run-admission:issue:' || sqlc.arg('issue_id')::uuid::text, 0)),
       pg_advisory_xact_lock(hashtextextended('run-admission:agent:' || sqlc.arg('agent_id')::uuid::text, 0));

-- name: GetNextTodoIssueForAgent :one
-- The agent's oldest todo issue with no pending run, when its workspace has a WIP cap (RC-329).
SELECT i.* FROM issue i JOIN workspace w ON w.id = i.workspace_id
WHERE i.workspace_id = sqlc.arg('workspace_id') AND i.assignee_type = 'agent' AND i.assignee_id = sqlc.arg('agent_id')
  AND i.status = 'todo' AND jsonb_typeof(w.settings->'dispatch') = 'object'
  AND COALESCE((w.settings->'dispatch'->>'wip_cap')::int, 3) > 0
  AND NOT EXISTS (SELECT 1 FROM agent_task_queue q WHERE q.issue_id = i.id
      AND q.status IN ('queued', 'dispatched', 'running', 'deferred', 'waiting_local_directory'))
ORDER BY i.created_at, i.id LIMIT 1;
