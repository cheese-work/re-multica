-- name: GetRunAdmissionFacts :one
-- Run admission inputs (RC-329). Counts run only for a gated workspace.
WITH t AS (
    SELECT i.*, w.settings, COALESCE(jsonb_typeof(w.settings->'dispatch') = 'object', false) AS gated
    FROM issue i JOIN workspace w ON w.id = i.workspace_id WHERE i.id = sqlc.arg('issue_id')
), last_run AS (
    SELECT q.context FROM agent_task_queue q, t
    WHERE t.gated AND q.issue_id = t.id AND q.agent_id = sqlc.arg('agent_id') AND q.status = 'completed'
    ORDER BY q.completed_at DESC LIMIT 1
), pr AS (
    -- Linked pull requests as last stored. Reviews and review comments are not
    -- stored, so an open one is always unknown.
    SELECT concat_ws(':', p.id, p.state, p.head_sha, p.checks_rollup_state, p.api_mergeable, p.api_merge_state_status, p.deployments) AS state,
        p.state IN ('open', 'draft') AS unknown
    FROM t JOIN issue_pull_request l ON l.issue_id = t.id JOIN github_pull_request p ON p.id = l.pull_request_id WHERE t.gated
    UNION ALL
    SELECT concat_ws(':', p.id, p.state, p.head_sha), p.state IN ('open', 'draft')
    FROM t JOIN issue_vcs_pull_request l ON l.issue_id = t.id JOIN vcs_pull_request p ON p.id = l.pull_request_id WHERE t.gated
)
SELECT t.settings, t.gated::boolean AS gated,
    COALESCE(st.category, CASE WHEN t.status IN ('backlog', 'todo') THEN 'unstarted' END, '')::text AS status_category,
    (CASE WHEN t.gated THEN (SELECT count(*) FROM agent_task_queue q
        WHERE q.issue_id = t.id AND q.created_at > now() - interval '7 days') ELSE 0 END)::int AS runs_7d,
    -- What a run reads or waits for: the issue, other actors' comments, its own closed questions, the
    -- trigger's instruction, linked pull requests, sub-issues, blockers and other agents' ended runs.
    (CASE WHEN t.gated THEN md5(concat_ws(E'\x1f', t.title, t.description, t.status, t.priority, t.assignee_type, t.assignee_id, t.properties,
        sqlc.arg('instruction')::text, (SELECT string_agg(c.id::text || '@' || c.updated_at::text, ',' ORDER BY c.id) FROM comment c
        WHERE c.issue_id = t.id AND (c.question_answered_at IS NOT NULL OR NOT (c.author_type = 'agent' AND c.author_id = sqlc.arg('agent_id')))),
        (SELECT string_agg(l.label_id::text, ',' ORDER BY l.label_id) FROM issue_to_label l WHERE l.issue_id = t.id),
        (SELECT string_agg(pr.state, ',' ORDER BY pr.state) FROM pr),
        (SELECT string_agg(concat_ws(':', o.id, o.status, o.assignee_id), ',' ORDER BY o.id) FROM issue o
            WHERE o.workspace_id = t.workspace_id AND (o.parent_issue_id = t.id OR o.id IN (
                SELECT b.blocker_issue_id FROM effective_issue_blocker b WHERE b.workspace_id = t.workspace_id AND b.issue_id = t.id))),
        (SELECT max(q.completed_at) FROM agent_task_queue q WHERE q.issue_id = t.id AND q.agent_id <> sqlc.arg('agent_id'))
        )) ELSE '' END)::text AS input_fingerprint,
    -- Empty (never unchanged) without a recorded fingerprint or while a pull request's state is unknown.
    (CASE WHEN EXISTS (SELECT 1 FROM pr WHERE pr.unknown) THEN '' ELSE COALESCE((SELECT context->>'input_fingerprint' FROM last_run), '') END)::text AS last_fingerprint,
    -- Answered: a completed run of this agent on the head that posted a comment.
    (t.gated AND sqlc.arg('head_sha')::text <> '' AND EXISTS (SELECT 1 FROM agent_task_queue q JOIN comment c ON c.source_task_id = q.id
        WHERE q.issue_id = t.id AND q.agent_id = sqlc.arg('agent_id') AND q.status = 'completed'
          AND q.context->>'head_sha' = sqlc.arg('head_sha')::text))::boolean AS head_answered,
    (CASE WHEN t.gated THEN (SELECT count(*) FROM issue o
        LEFT JOIN issue_status os ON os.workspace_id = o.workspace_id AND os.key = o.status
        WHERE o.workspace_id = t.workspace_id AND o.assignee_type = 'agent' AND o.assignee_id = sqlc.arg('agent_id') AND o.id <> t.id
          -- A todo issue holds a slot from the moment its run is queued.
          AND (COALESCE(os.category, CASE WHEN o.status IN ('in_progress', 'in_review', 'blocked') THEN 'started' END) = 'started'
            OR (COALESCE(os.category, CASE WHEN o.status = 'todo' THEN 'unstarted' END) = 'unstarted'
              AND EXISTS (SELECT 1 FROM agent_task_queue q WHERE q.issue_id = o.id AND q.agent_id = sqlc.arg('agent_id')
                AND q.status IN ('queued', 'dispatched', 'running', 'deferred', 'waiting_local_directory'))))
    ) ELSE 0 END)::int AS owner_started,
    -- Burn governor (RC-659): its latest decision and the agent's load.
    (t.priority = 'urgent')::boolean AS urgent,
    COALESCE((SELECT b.steps FROM burn_decision b WHERE t.gated AND b.workspace_id = t.workspace_id ORDER BY b.at DESC LIMIT 1), 0)::int AS burn_steps,
    COALESCE((SELECT b.urgent_only FROM burn_decision b WHERE t.gated AND b.workspace_id = t.workspace_id ORDER BY b.at DESC LIMIT 1), false)::boolean AS burn_urgent_only,
    (CASE WHEN t.gated THEN (SELECT count(*) FROM agent_task_queue q WHERE q.agent_id = sqlc.arg('agent_id')
        AND q.status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')) ELSE 0 END)::int AS active_runs,
    COALESCE((SELECT a.max_concurrent_tasks FROM agent a WHERE a.id = sqlc.arg('agent_id')), 1)::int AS agent_limit
FROM t LEFT JOIN issue_status st ON st.workspace_id = t.workspace_id AND st.key = t.status;

-- name: LockRunAdmission :exec
-- Serializes admission and insert per issue (run cap), then per agent (WIP).
SELECT pg_advisory_xact_lock(hashtextextended('run-admission:issue:' || sqlc.arg('issue_id')::uuid::text, 0)),
       pg_advisory_xact_lock(hashtextextended('run-admission:agent:' || sqlc.arg('agent_id')::uuid::text, 0));

-- name: GetNextTodoIssueForAgent :one
-- The agent's oldest todo issue with no pending run, when its workspace has a WIP cap
-- (RC-329) or applies the burn governor (RC-659).
SELECT i.* FROM issue i JOIN workspace w ON w.id = i.workspace_id
WHERE i.workspace_id = sqlc.arg('workspace_id') AND i.assignee_type = 'agent' AND i.assignee_id = sqlc.arg('agent_id')
  AND i.status = 'todo' AND jsonb_typeof(w.settings->'dispatch') = 'object'
  AND (COALESCE((w.settings->'dispatch'->>'wip_cap')::int, 0) > 0
      OR COALESCE((w.settings->'dispatch'->>'burn_governor')::boolean, false))
  AND NOT EXISTS (SELECT 1 FROM agent_task_queue q WHERE q.issue_id = i.id
      AND q.status IN ('queued', 'dispatched', 'running', 'deferred', 'waiting_local_directory'))
ORDER BY i.created_at, i.id LIMIT 1;
