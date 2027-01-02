-- name: LockPilotAccess :one
-- A NULL task checks the connection. Serialize finalization and start/replay
-- with credential rotation. Never wait for runtime locks in reverse order.
SELECT d.id FROM daemon_token d
JOIN agent_runtime r ON r.id = d.pilot_runtime_id AND r.pilot_generation = d.pilot_generation
    AND r.workspace_id = d.workspace_id AND r.owner_id = d.owner_id AND r.daemon_id = d.daemon_id
JOIN member m ON m.workspace_id = r.workspace_id AND m.user_id = r.owner_id
WHERE d.token_hash = @token_hash AND d.purpose = 'pilot' AND d.expires_at > clock_timestamp()
  AND r.id = @runtime_id AND r.pilot_generation = @generation AND r.provider = 'codex'
  AND EXISTS (SELECT 1 FROM pilot_runtime_pin p WHERE p.runtime_id = r.id
              AND p.workspace_id = r.workspace_id AND p.generation = r.pilot_generation)
  AND (sqlc.narg(task_id)::uuid IS NULL OR EXISTS (
      SELECT 1 FROM agent_task_queue t WHERE t.id = sqlc.narg(task_id)
      AND pilot_route_allows(t, r, true)))
FOR SHARE OF d, r, m NOWAIT;
