-- A project folder exists on one machine. When the ordered fallback moved an
-- agent away from that machine, its tasks for the project wait until the agent
-- is back, instead of running elsewhere without the folder. A runtime chosen by
-- a person ('manual', 'order_saved') is never held back, and an agent without
-- moves stops at the first condition.
CREATE OR REPLACE FUNCTION runtime_fallback_holds_task(
    agent uuid, runtime uuid, issue uuid, chat uuid, run uuid
) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT COALESCE((
        SELECT m.reason NOT IN ('manual', 'order_saved')
        FROM agent_runtime_move m
        WHERE m.agent_id = agent AND m.applied
        ORDER BY m.created_at DESC, m.id DESC
        LIMIT 1
    ), false) AND COALESCE((
        SELECT bool_and(here.id IS NULL)
        FROM project_resource pr
        JOIN agent_runtime_pool_member p ON p.agent_id = agent AND p.position IS NOT NULL
        JOIN agent_runtime owner ON owner.id = p.runtime_id AND owner.daemon_id = pr.resource_ref->>'daemon_id'
        LEFT JOIN agent_runtime here ON here.id = runtime AND here.daemon_id = owner.daemon_id
        WHERE pr.resource_type = 'local_directory'
          AND pr.project_id = COALESCE(
              (SELECT i.project_id FROM issue i WHERE i.id = issue),
              (SELECT c.project_id FROM chat_session c WHERE c.id = chat),
              (SELECT a.project_id FROM autopilot_run r JOIN autopilot a ON a.id = r.autopilot_id WHERE r.id = run))
    ), false)
$$;
