-- name: GetMachineShutdownState :one
-- What still needs the machine behind one runtime. A daemon can serve several
-- workspaces, so every runtime with its daemon_id counts: the caller's workspace
-- gets a run count, any other only a yes or no. An offline runtime elsewhere
-- takes no work and does not hold the machine back unless it still has a run.
WITH machine AS (
    SELECT id, status, paused_at, workspace_id = @workspace_id::uuid AS here
    FROM agent_runtime
    WHERE daemon_id = @daemon_id::text
), active AS (
    SELECT m.here FROM machine m
    JOIN agent_task_queue t ON t.runtime_id = m.id
    WHERE t.status IN ('dispatched', 'running', 'waiting_local_directory')
)
SELECT
    (SELECT count(*) FROM active WHERE here)::bigint AS running,
    EXISTS (SELECT 1 FROM machine WHERE here AND paused_at IS NULL)::bool AS taking_work,
    (EXISTS (SELECT 1 FROM active WHERE NOT here)
     OR EXISTS (SELECT 1 FROM machine WHERE NOT here AND paused_at IS NULL AND status = 'online'))::bool AS elsewhere;
