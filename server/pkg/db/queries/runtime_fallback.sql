-- name: ListRuntimeFallbackEntries :many
-- Every ordered entry of every live agent, with what the fallback planner needs
-- to judge it. An empty agent_id lists all agents (the sweep). LEFT JOIN keeps
-- entries whose runtime is gone; they read as unusable.
--
-- exhausted: the provider of a workspace is out when a run failed on its quota
-- within the last hour, three runs failed on quota or rate limit within it, or
-- a runtime that refused a run still reports a used-up window that has not
-- reset. A completed run ends this only if it started after the failure, and
-- while the failed runtime's window is used up, only if it ran there.
-- The windows are those the daemon holds its claims on (exhaustedUntil in
-- provider_breaker.go): change both together. 32 days covers a monthly window.
-- The daemon lifts its hold on a probe run's first answer; this waits for the
-- run to complete, so it can only call a provider back later, never earlier.
WITH failed AS (
    SELECT rt.workspace_id, rt.provider, t.runtime_id, t.completed_at, t.failure_reason,
           EXISTS (
               SELECT 1 FROM runtime_rate_limit rl, jsonb_array_elements(
                   CASE WHEN jsonb_typeof(rl.snapshot->'windows') = 'array' THEN rl.snapshot->'windows' ELSE '[]'::jsonb END) w
               WHERE rl.runtime_id = t.runtime_id
                 AND (w->>'status' = 'rejected' OR (w->>'used_percent')::float8 >= 100)
                 AND (w->>'resets_at')::timestamptz > sqlc.arg('now')::timestamptz) AS capped
    FROM agent_task_queue t
    JOIN agent_runtime rt ON rt.id = t.runtime_id
    WHERE t.status = 'failed'
      AND t.completed_at > sqlc.arg('now')::timestamptz - interval '32 days'
      AND t.failure_reason IN ('agent_error.provider_quota_limit', 'agent_error.provider_capacity_or_rate_limit')
      AND (sqlc.narg('workspace_id')::uuid IS NULL OR rt.workspace_id = sqlc.narg('workspace_id')::uuid)
), exhausted AS (
    SELECT f.workspace_id, f.provider
    FROM failed f
    WHERE NOT EXISTS (
        SELECT 1 FROM agent_task_queue ok
        JOIN agent_runtime okrt ON okrt.id = ok.runtime_id
        WHERE ok.status = 'completed' AND ok.completed_at > f.completed_at AND ok.started_at > f.completed_at
          AND okrt.workspace_id = f.workspace_id AND okrt.provider = f.provider
          AND (ok.runtime_id = f.runtime_id OR NOT f.capped))
    GROUP BY f.workspace_id, f.provider
    HAVING count(*) FILTER (WHERE f.completed_at > sqlc.arg('now')::timestamptz - interval '1 hour'
                              AND f.failure_reason = 'agent_error.provider_quota_limit') > 0
        OR count(*) FILTER (WHERE f.completed_at > sqlc.arg('now')::timestamptz - interval '1 hour') >= 3
        OR bool_or(f.capped)
)
SELECT p.agent_id, p.runtime_id, p.workspace_id, p.position::int AS position, p.model, p.exclusive_tags,
       COALESCE(policy.active_limit->>'mode', '')::text AS limit_mode,
       COALESCE((policy.active_limit->'hold_agents') ? a.id::text, false)::bool AS brake_held,
       p.healthy, p.health_changed_at, p.authorized_by, p.approval_id, p.updated_at,
       a.runtime_id AS current_runtime_id, a.owner_id AS agent_owner_id,
       (rt.id IS NOT NULL AND rt.pilot_generation IS NULL)::bool AS runtime_present,
       COALESCE(rt.status = 'online', false)::bool AS online,
       (rt.paused_at IS NOT NULL)::bool AS paused,
       COALESCE(rt.provider, '')::text AS provider,
       EXISTS (SELECT 1 FROM exhausted x
               WHERE x.workspace_id = p.workspace_id AND x.provider = rt.provider) AS exhausted,
       EXISTS (
           SELECT 1 FROM runtime_rate_limit rl, jsonb_array_elements(
               CASE WHEN jsonb_typeof(rl.snapshot->'windows') = 'array' THEN rl.snapshot->'windows' ELSE '[]'::jsonb END) sample
           WHERE rl.runtime_id = rt.id
             AND (sample->>'status' = 'rejected' OR (sample->>'used_percent')::float8 >= 100)
             AND (sample->>'resets_at')::timestamptz > sqlc.arg('now')::timestamptz
       ) AS quota_capped,
       COALESCE((rt.metadata->>'provider_hold_since')::timestamptz
                < sqlc.arg('now')::timestamptz - interval '60 seconds', false)::bool AS provider_held,
       COALESCE(runtime_prompt_cache_held(rt.id, p.workspace_id, sqlc.arg('now')::timestamptz), false)::bool AS cache_held,
       rt.owner_id, rt.visibility, rt.shared_with,
       EXISTS (SELECT 1 FROM member m
               WHERE m.workspace_id = p.workspace_id AND m.user_id = p.authorized_by) AS authorizer_is_member,
       COALESCE(w.settings->>'runtime_fallback_enabled' = 'true', false)::bool AS enabled
FROM agent_runtime_pool_member p
JOIN agent a ON a.id = p.agent_id AND a.workspace_id = p.workspace_id AND a.archived_at IS NULL
JOIN workspace w ON w.id = p.workspace_id
LEFT JOIN agent_runtime rt ON rt.id = p.runtime_id AND rt.workspace_id = p.workspace_id
CROSS JOIN LATERAL (SELECT active_provider_limit(w.settings->'provider_limits', rt.provider, sqlc.arg('now')::timestamptz) AS active_limit) policy
WHERE p.position IS NOT NULL
  AND (sqlc.narg('agent_id')::uuid IS NULL OR p.agent_id = sqlc.narg('agent_id')::uuid)
  AND (sqlc.narg('workspace_id')::uuid IS NULL OR p.workspace_id = sqlc.narg('workspace_id')::uuid)
ORDER BY p.agent_id, p.position, p.runtime_id;

-- name: SetRuntimeFallbackHealth :exec
UPDATE agent_runtime_pool_member
SET healthy = @healthy, health_changed_at = @changed_at
WHERE agent_id = @agent_id AND runtime_id = @runtime_id AND healthy <> @healthy;

-- name: GetLastRuntimeMove :one
SELECT * FROM agent_runtime_move
WHERE agent_id = @agent_id AND (applied OR NOT @applied_only::bool)
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: ListLastRuntimeMoves :many
-- Per agent, the newest applied move and the newest recorded-only one.
SELECT DISTINCT ON (agent_id, applied) * FROM agent_runtime_move
WHERE agent_id = ANY(@agent_ids::uuid[])
ORDER BY agent_id, applied, created_at DESC, id DESC;

-- name: InsertRuntimeMove :exec
INSERT INTO agent_runtime_move (agent_id, created_at, workspace_id, from_runtime_id, to_runtime_id, reason, applied)
VALUES (@agent_id, @created_at, @workspace_id, @from_runtime_id, @to_runtime_id, @reason, @applied);

-- name: ListUnstartedDispatchedTasks :many
-- Tasks handed to a daemon that has not started them. leased means the daemon
-- was still preparing the task a moment ago, so a move has to wait for it.
-- NOWAIT because the caller holds the agent: a failure report holds the task
-- and then needs the agent for its retry, so waiting here would deadlock.
SELECT id, runtime_id, dispatched_at,
       COALESCE(prepare_lease_expires_at > now(), false)::bool AS leased
FROM agent_task_queue
WHERE agent_id = @agent_id AND status = 'dispatched' AND started_at IS NULL AND pilot_runtime_id IS NULL
FOR UPDATE NOWAIT;

-- name: SaveAgentSettingsToFallbackEntry :exec
-- The agent row is the truth for the entry it runs on, so an edit made in the
-- agent settings is kept when the agent leaves that entry.
UPDATE agent_runtime_pool_member p
SET model = a.model, thinking_level = a.thinking_level, service_tier = a.service_tier,
    custom_args = a.custom_args, custom_args_sealed = a.custom_args_sealed, approval_id = NULL, updated_at = now()
FROM agent a
WHERE a.id = @agent_id AND p.agent_id = a.id AND p.runtime_id = a.runtime_id AND p.position IS NOT NULL
  AND (p.model, p.thinking_level, p.service_tier, p.custom_args, p.custom_args_sealed)
    IS DISTINCT FROM (a.model, a.thinking_level, a.service_tier, a.custom_args, a.custom_args_sealed);

-- name: ApplyFallbackEntryToAgent :one
-- Binds the agent to an entry and gives it that entry's settings. Sealed values
-- are bound to the workspace, not the row, so they copy as they are.
UPDATE agent a
SET runtime_id = p.runtime_id, runtime_mode = rt.runtime_mode,
    model = p.model, thinking_level = p.thinking_level, service_tier = p.service_tier,
    custom_args = p.custom_args, custom_args_sealed = p.custom_args_sealed, updated_at = now()
FROM agent_runtime_pool_member p
JOIN agent_runtime rt ON rt.id = p.runtime_id
WHERE a.id = @agent_id AND p.agent_id = a.id AND p.runtime_id = @runtime_id AND p.position IS NOT NULL
RETURNING a.*;

-- name: AgentHasRuntimeOrder :one
SELECT EXISTS (SELECT 1 FROM agent_runtime_pool_member WHERE agent_id = $1 AND position IS NOT NULL);

-- name: ListRuntimeOrderSettings :many
SELECT runtime_id, model, thinking_level, service_tier, custom_args, custom_args_sealed, updated_at, authorized_by, approval_id
FROM agent_runtime_pool_member
WHERE agent_id = $1 AND position IS NOT NULL
ORDER BY position, runtime_id;

-- name: UpsertRuntimeOrderEntry :exec
-- Health is left alone, so reordering does not restart the stable period.
INSERT INTO agent_runtime_pool_member (agent_id, runtime_id, workspace_id, position, model, thinking_level, service_tier, custom_args, custom_args_sealed, authorized_by)
VALUES (@agent_id, @runtime_id, @workspace_id, @position::int, @model, @thinking_level, @service_tier, @custom_args, @custom_args_sealed, @authorized_by)
ON CONFLICT (agent_id, runtime_id) DO UPDATE
SET position = EXCLUDED.position, model = EXCLUDED.model, thinking_level = EXCLUDED.thinking_level, service_tier = EXCLUDED.service_tier,
    custom_args = EXCLUDED.custom_args, custom_args_sealed = EXCLUDED.custom_args_sealed, authorized_by = EXCLUDED.authorized_by, approval_id = NULL, updated_at = now();

-- name: UnlistRuntimeOrderEntriesExcept :exec
-- Removing a backup ends its authorization, but keeps the runtime's arguments.
UPDATE agent_runtime_pool_member
SET position = NULL, authorized_by = NULL, approval_id = NULL, model = NULL,
    thinking_level = NULL, service_tier = NULL, healthy = false, health_changed_at = now(), updated_at = now()
WHERE agent_id = @agent_id AND position IS NOT NULL AND NOT (runtime_id = ANY(@keep::uuid[]));

-- name: GetRuntimeArguments :one
SELECT custom_args, custom_args_sealed FROM agent_runtime_pool_member
WHERE agent_id = @agent_id AND runtime_id = @runtime_id AND workspace_id = @workspace_id;

-- name: RecordManualRuntimeMove :exec
-- Save the outgoing arguments even outside an order. Listed entries were
-- already synchronized by SaveAgentSettingsToFallbackEntry. Only an actual
-- order needs a move record to stop automatic moves.
WITH saved AS (
    INSERT INTO agent_runtime_pool_member AS p (agent_id, runtime_id, workspace_id, custom_args, custom_args_sealed)
    SELECT id, runtime_id, workspace_id, custom_args, custom_args_sealed
    FROM agent WHERE id = @agent_id AND runtime_id IS NOT NULL
    ON CONFLICT (agent_id, runtime_id) DO UPDATE
    SET custom_args = EXCLUDED.custom_args, custom_args_sealed = EXCLUDED.custom_args_sealed, updated_at = now()
    WHERE p.position IS NULL
)
INSERT INTO agent_runtime_move (agent_id, workspace_id, from_runtime_id, to_runtime_id, reason, applied)
SELECT a.id, a.workspace_id, a.runtime_id, @to_runtime_id, 'manual', true
FROM agent a
WHERE a.id = @agent_id
  AND EXISTS (SELECT 1 FROM agent_runtime_pool_member p WHERE p.agent_id = a.id AND p.position IS NOT NULL);

-- name: CountTasksOnLostRuntimes :one
-- The agent's unfinished tasks on an offline runtime it is no longer bound to.
-- They stay active until the reconnect grace ends, but must not use up the
-- agent's limit on the machine it moved to. When that machine is online again
-- its tasks count again, so no new work starts until the agent is back under
-- its limit.
SELECT count(*) FROM agent_task_queue t
JOIN agent_runtime rt ON rt.id = t.runtime_id
WHERE t.agent_id = @agent_id AND t.runtime_id <> @current_runtime_id
  AND t.status IN ('dispatched', 'running', 'waiting_local_directory')
  AND rt.status = 'offline';

-- name: LockProviderOutageNotice :exec
SELECT pg_advisory_xact_lock(hashtextextended('provider-outage:' || sqlc.arg('workspace_id')::uuid::text || ':' || sqlc.arg('provider')::text, 0));

-- name: HasRuntimeManagerNotice :one
-- Cache notices are keyed by the triggering run. A provider outage ends on a successful run.
SELECT EXISTS (
    SELECT 1 FROM inbox_item i
    WHERE i.workspace_id = sqlc.arg('workspace_id') AND i.details @> sqlc.arg('details')::jsonb
      AND (sqlc.arg('details')::jsonb->>'exhausted_provider' IS NULL OR NOT EXISTS (
          SELECT 1 FROM agent_task_queue t
          JOIN agent_runtime rt ON rt.id = t.runtime_id
          WHERE t.status = 'completed' AND t.completed_at > i.created_at
            AND rt.workspace_id = i.workspace_id AND rt.provider = sqlc.arg('details')::jsonb->>'exhausted_provider'))
);

-- name: SetRuntimeProviderHold :exec
-- Only change this metadata key; repeated heartbeats do not rewrite the row.
-- An explicit report with no timestamp clears a previous hold.
UPDATE agent_runtime
SET metadata = CASE WHEN sqlc.narg('since')::timestamptz IS NULL
    THEN COALESCE(metadata, '{}'::jsonb) - 'provider_hold_since'
    ELSE jsonb_set(COALESCE(metadata, '{}'::jsonb), '{provider_hold_since}', to_jsonb(sqlc.narg('since')::timestamptz)) END
WHERE id = @id
  AND (metadata->>'provider_hold_since')::timestamptz IS DISTINCT FROM sqlc.narg('since')::timestamptz;

-- name: SetApprovedRuntimeOrder :execrows
UPDATE agent_runtime_pool_member p
SET position = (e.position - 1)::int, authorized_by = @approved_by, approval_id = @approval_id, updated_at = clock_timestamp()
FROM unnest(@runtime_ids::uuid[]) WITH ORDINALITY e(runtime_id, position)
WHERE p.agent_id = @agent_id AND p.runtime_id = e.runtime_id AND p.position IS NOT NULL;

-- name: ApprovedRuntimeOrderCurrent :one
SELECT a.custom_args AS agent_args, a.custom_args_sealed AS agent_args_sealed,
       active.custom_args AS entry_args, active.custom_args_sealed AS entry_args_sealed
FROM agent a
JOIN agent_runtime_pool_member active ON active.agent_id = a.id AND active.runtime_id = a.runtime_id AND active.position IS NOT NULL
JOIN agent_config_proposal approval ON approval.id = @approval_id AND approval.target_agent_id = a.id AND approval.workspace_id = a.workspace_id
    AND approval.operation = 'agent.runtime-order.update.v1' AND approval.status = 'applied'
    AND approval.changes->>'agent_owner_id' = a.owner_id::text
WHERE a.id = @agent_id
  AND (active.model, active.thinking_level, active.service_tier) IS NOT DISTINCT FROM (a.model, a.thinking_level, a.service_tier)
  AND EXISTS (SELECT 1 FROM member m WHERE m.workspace_id = a.workspace_id AND m.user_id = approval.applied_by FOR SHARE OF m NOWAIT)
  AND EXISTS (
    SELECT 1 FROM agent_runtime_pool_member p WHERE p.agent_id = a.id AND p.position IS NOT NULL
    HAVING bool_and(p.approval_id IS NOT DISTINCT FROM approval.id AND p.authorized_by IS NOT DISTINCT FROM approval.applied_by)
       AND to_jsonb(array_agg(p.runtime_id ORDER BY p.position, p.runtime_id)) = approval.changes->'runtime_order'
  );

-- name: RuntimeFallbackDestinationCurrent :one
SELECT EXISTS (SELECT 1 FROM agent_runtime_pool_member
    WHERE agent_id = @agent_id AND runtime_id = @runtime_id AND position IS NOT NULL AND updated_at = @updated_at);

-- name: SyncApprovedAgentFallbackSettings :exec
-- Apply only the fields approved by the settings card to the active entry.
UPDATE agent_runtime_pool_member p
SET model = CASE WHEN @set_model::bool THEN a.model ELSE p.model END,
    custom_args = CASE WHEN @set_args::bool THEN a.custom_args ELSE p.custom_args END,
    custom_args_sealed = CASE WHEN @set_args::bool THEN a.custom_args_sealed ELSE p.custom_args_sealed END,
    updated_at = clock_timestamp()
FROM agent a
WHERE a.id = @agent_id AND p.agent_id = a.id AND p.runtime_id = a.runtime_id AND p.position IS NOT NULL;
