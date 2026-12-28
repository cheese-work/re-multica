-- name: ListRuntimeCapacityObservationWorkspaces :many
SELECT id FROM workspace
WHERE settings->'runtime_capacity_spill_observe' = 'true'::jsonb
ORDER BY id;

-- name: ListRuntimeCapacityWaits :many
-- Read queued rows only after a fresh slot report says the source is full.
-- Include ineligible waits so the observation can explain a zero yield.
SELECT t.id, t.agent_id, COALESCE(t.fire_at, t.created_at)::timestamptz AS queued_at,
       (CASE
         WHEN a.runtime_id IS DISTINCT FROM t.runtime_id THEN 'binding_changed'
         WHEN t.started_at IS NOT NULL OR t.dispatched_at IS NOT NULL
              OR t.first_dispatched_at IS NOT NULL OR t.prepare_lease_expires_at IS NOT NULL THEN 'previously_dispatched'
         WHEN t.session_id IS NOT NULL OR t.work_dir IS NOT NULL OR t.durable_work_dir IS NOT NULL THEN 'session_or_workdir'
         WHEN t.issue_id IS NULL OR i.id IS NULL OR t.chat_session_id IS NOT NULL OR t.autopilot_run_id IS NOT NULL
              OR t.doc_id IS NOT NULL OR t.retry_of_task_id IS NOT NULL OR t.rerun_of_task_id IS NOT NULL
              OR t.parent_task_id IS NOT NULL OR t.context->>'wakeup_id' IS NOT NULL THEN 'not_fresh_issue_run'
         WHEN t.not_before > now() THEN 'not_due'
         WHEN EXISTS (SELECT 1 FROM project_resource p WHERE p.project_id = i.project_id
                      AND p.resource_type = 'local_directory') THEN 'project_folder'
         WHEN EXISTS (SELECT 1 FROM agent_task_run_preset p WHERE p.task_id = t.id) THEN 'runtime_preset'
         WHEN EXISTS (SELECT 1 FROM agent_task_queue previous
                      WHERE previous.issue_id = t.issue_id AND previous.agent_id = t.agent_id AND previous.id <> t.id
                        AND (previous.session_id IS NOT NULL OR previous.work_dir IS NOT NULL
                             OR previous.durable_work_dir IS NOT NULL)) THEN 'session_or_workdir'
         WHEN EXISTS (SELECT 1 FROM agent_task_queue active
                      WHERE active.issue_id = t.issue_id AND active.agent_id = t.agent_id
                        AND active.status IN ('dispatched', 'running', 'waiting_local_directory')) THEN 'issue_busy'
         WHEN (SELECT count(*) FROM agent_task_queue active WHERE active.agent_id = t.agent_id
               AND active.status IN ('dispatched', 'running', 'waiting_local_directory')) >= a.max_concurrent_tasks THEN 'agent_full'
         ELSE ''
       END)::text AS blocker
FROM agent_task_queue t
JOIN agent a ON a.id = t.agent_id
LEFT JOIN issue i ON i.id = t.issue_id AND i.workspace_id = a.workspace_id
WHERE t.status = 'queued' AND t.runtime_id = @runtime_id
  AND a.workspace_id = @workspace_id AND a.archived_at IS NULL
ORDER BY t.created_at, t.id;
