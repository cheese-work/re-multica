-- name: TaskRequiresExternalRunIsolation :one
WITH RECURSIVE lineage(id) AS (
    SELECT sqlc.arg(task_id)::uuid
    UNION
    SELECT previous.id
    FROM lineage
    JOIN agent_task_queue current_task ON current_task.id = lineage.id
    JOIN agent_task_queue previous ON previous.id IN (
        current_task.parent_task_id,
        current_task.rerun_of_task_id,
        current_task.delegated_from_task_id
    )
)
SELECT (EXISTS (
    SELECT 1
    FROM lineage
    JOIN agent_task_queue task ON task.id = lineage.id
    JOIN agent ON agent.id = task.agent_id
    JOIN channel_installation installation
      ON installation.agent_id = agent.id AND installation.workspace_id = agent.workspace_id
    WHERE installation.status = 'active'
) OR EXISTS (
    SELECT 1
    FROM lineage
    JOIN agent_task_queue task ON task.id = lineage.id
    JOIN agent ON agent.id = task.agent_id
    JOIN autopilot ON autopilot.workspace_id = agent.workspace_id
    JOIN autopilot_trigger trigger ON trigger.autopilot_id = autopilot.id
    LEFT JOIN squad ON autopilot.assignee_type = 'squad' AND squad.id = autopilot.assignee_id
                       AND squad.workspace_id = agent.workspace_id
    WHERE autopilot.status = 'active' AND trigger.kind = 'webhook' AND trigger.enabled
      AND ((autopilot.assignee_type = 'agent' AND autopilot.assignee_id = agent.id)
           OR squad.leader_id = agent.id)
) OR EXISTS (
    SELECT 1
    FROM lineage
    JOIN agent_task_queue task ON task.id = lineage.id
    LEFT JOIN issue ON issue.id = task.issue_id
    WHERE right(issue.origin_type, 5) = '_chat'
       OR task.channel_context_revision IS NOT NULL
       OR EXISTS (SELECT 1 FROM channel_task_delivery delivery WHERE delivery.task_id = task.id)
       OR EXISTS (SELECT 1 FROM channel_chat_session_binding binding WHERE binding.chat_session_id = task.chat_session_id)
       OR EXISTS (
           SELECT 1 FROM autopilot_run run
           WHERE run.source = 'webhook' AND (run.id = task.autopilot_run_id OR run.issue_id = task.issue_id)
       )
))::boolean AS required;
