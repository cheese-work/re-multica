-- name: UpsertDeploymentState :execrows
-- The latest successful deployment of a repository environment (RC-308),
-- ordered by (time, GitHub status id). A late or repeated delivery of an
-- earlier status changes nothing, even within the same second.
INSERT INTO github_deployment_state (workspace_id, repo_owner, repo_name, environment, sha, deployed_at, status_id)
SELECT @workspace_id, lower(@repo_owner::text), lower(@repo_name::text), @environment::text, @sha::text, @deployed_at, @status_id::bigint
WHERE EXISTS (SELECT 1 FROM workspace WHERE workspace.id = @workspace_id FOR KEY SHARE)
ON CONFLICT (workspace_id, repo_owner, repo_name, environment) DO UPDATE
SET sha = EXCLUDED.sha, deployed_at = EXCLUDED.deployed_at, status_id = EXCLUDED.status_id
WHERE (github_deployment_state.deployed_at, github_deployment_state.status_id) < (EXCLUDED.deployed_at, EXCLUDED.status_id);

-- name: ListStaleDeploymentChecks :many
-- Stale deployed waits first, then stale transition evidence for open issues.
-- A pull request/environment is checked at most once per sweep.
WITH waits AS (
    SELECT issue_id, condition ->> 'environment' AS environment FROM issue_wakeup
    WHERE enabled AND condition ->> 'type' = 'deployed'
    UNION ALL
    SELECT id, 'live' FROM issue
    WHERE metadata @> '{"delivery_wait":"pipeline"}' OR metadata @> '{"delivery_wait":"live"}'
), pending AS (
    SELECT ipr.pull_request_id, w.environment, 0 AS priority
    FROM waits w JOIN issue_pull_request ipr ON ipr.issue_id = w.issue_id
    UNION ALL
    SELECT pr.id, 'live', 1 FROM workspace w
    JOIN github_pull_request pr ON pr.workspace_id = w.id AND pr.state = 'merged' AND pr.delivery_class IN ('pipeline', 'live')
    WHERE w.settings -> 'transition_evidence_gate' -> 'enabled' = 'true'::jsonb
        AND COALESCE(NULLIF(lower(w.settings -> 'transition_evidence_gate' ->> 'repository'), ''),
            lower(pr.repo_owner || '/' || pr.repo_name)) = lower(pr.repo_owner || '/' || pr.repo_name)
        AND EXISTS (SELECT 1 FROM issue_pull_request ipr JOIN issue i ON i.id = ipr.issue_id
            WHERE ipr.pull_request_id = pr.id AND i.status NOT IN ('done', 'cancelled'))
)
SELECT pr.id, pr.installation_id, pr.repo_owner, pr.repo_name, pr.pr_number, st.environment, st.sha
FROM pending p
JOIN github_pull_request pr ON pr.id = p.pull_request_id AND pr.state = 'merged'
JOIN github_deployment_state st ON st.workspace_id = pr.workspace_id AND st.repo_owner = lower(pr.repo_owner)
    AND st.repo_name = lower(pr.repo_name) AND st.environment = p.environment
WHERE (pr.deployments -> st.environment ->> 'sha') IS DISTINCT FROM st.sha
    AND COALESCE((pr.deployments -> st.environment ->> 'checked_at')::timestamptz, '-infinity'::timestamptz) < @sweep_started_at::timestamptz
GROUP BY pr.id, st.environment, st.sha
ORDER BY min(p.priority), COALESCE((pr.deployments -> st.environment ->> 'checked_at')::timestamptz, '-infinity'::timestamptz)
LIMIT 50;

-- name: SetPullRequestDeployVerdict :exec
-- Whether the deployment at sha contains the merge. Without sha (the check
-- failed) only checked_at moves, so the next sweep retries.
UPDATE github_pull_request
SET deployments = jsonb_set(deployments, ARRAY[@environment::text],
    CASE WHEN sqlc.narg(sha)::text IS NULL THEN COALESCE(deployments -> @environment::text, '{}'::jsonb)
         ELSE jsonb_build_object('sha', sqlc.narg(sha)::text, 'included', @included::boolean, 'merge_sha', @merge_sha::text) END
    || jsonb_build_object('checked_at', @checked_at::timestamptz))
WHERE id = @id;

-- name: ListDeployedDeliveryWaits :many
-- Issues with a held merge (RC-308) whose linked pull requests are all merged
-- and in their repository's latest live deployment, a page at a time by id.
-- issue_id narrows to one.
SELECT i.id, i.workspace_id FROM issue i
WHERE (i.metadata @> '{"delivery_wait":"pipeline"}' OR i.metadata @> '{"delivery_wait":"live"}')
  AND (sqlc.narg(issue_id)::uuid IS NULL OR i.id = sqlc.narg(issue_id)::uuid)
  AND i.id > @after::uuid
  AND EXISTS (SELECT 1 FROM issue_pull_request ipr WHERE ipr.issue_id = i.id)
  AND NOT EXISTS (
    SELECT 1 FROM issue_pull_request ipr
    JOIN github_pull_request pr ON pr.id = ipr.pull_request_id
    LEFT JOIN github_deployment_state st ON st.workspace_id = pr.workspace_id AND st.repo_owner = lower(pr.repo_owner)
        AND st.repo_name = lower(pr.repo_name) AND st.environment = 'live'
    WHERE ipr.issue_id = i.id AND (pr.state <> 'merged' OR st.sha IS NULL
        OR (pr.deployments -> 'live' ->> 'sha') IS DISTINCT FROM st.sha
        OR NOT COALESCE((pr.deployments -> 'live' ->> 'included')::boolean, false)))
  AND NOT EXISTS (
    SELECT 1 FROM issue_vcs_pull_request ipr
    JOIN vcs_pull_request pr ON pr.id = ipr.pull_request_id
    WHERE ipr.issue_id = i.id AND pr.state <> 'merged')
ORDER BY i.id
LIMIT 50;

-- name: ListStrandedDeliveries :many
-- Issues in the merge status although every linked pull request is merged
-- (RC-308), a page at a time by id.
SELECT i.* FROM issue i
WHERE i.workspace_id = @workspace_id AND i.status = @status AND i.id > @after::uuid AND i.triage_state IS NULL
  AND (EXISTS (SELECT 1 FROM issue_pull_request ipr WHERE ipr.issue_id = i.id)
    OR EXISTS (SELECT 1 FROM issue_vcs_pull_request ipr WHERE ipr.issue_id = i.id))
  AND NOT EXISTS (
    SELECT 1 FROM issue_pull_request ipr JOIN github_pull_request pr ON pr.id = ipr.pull_request_id
    WHERE ipr.issue_id = i.id AND pr.state <> 'merged')
  AND NOT EXISTS (
    SELECT 1 FROM issue_vcs_pull_request ipr JOIN vcs_pull_request pr ON pr.id = ipr.pull_request_id
    WHERE ipr.issue_id = i.id AND pr.state <> 'merged')
ORDER BY i.id
LIMIT 50;

-- name: HasDeliveryRun :one
-- Whether the handler has, or had, a run on this step since the last merge.
-- A failed or cancelled run does not count.
SELECT EXISTS (
  SELECT 1 FROM agent_task_queue t
  WHERE t.issue_id = @issue_id AND t.workflow_step = @step::text
    AND (t.agent_id = @handler_id::uuid OR t.squad_id = @handler_id::uuid)
    AND t.status NOT IN ('failed', 'cancelled')
    AND t.created_at >= COALESCE((
      SELECT max(pr.merged_at) FROM issue_pull_request ipr
      JOIN github_pull_request pr ON pr.id = ipr.pull_request_id
      WHERE ipr.issue_id = @issue_id), '-infinity'));

-- name: HoldStrandedDelivery :one
-- Puts a stranded issue under the deployment hold, handing it to the step's
-- handler when given. Nothing is written if the issue changed since it was read.
UPDATE issue SET
    metadata = jsonb_set(metadata, '{delivery_wait}', to_jsonb(@class::text)),
    assignee_type = COALESCE(sqlc.narg('assignee_type')::text, assignee_type),
    assignee_id = COALESCE(sqlc.narg('assignee_id')::uuid, assignee_id),
    revision = revision + 1,
    last_activity_at = GREATEST(COALESCE(last_activity_at, updated_at), now()),
    updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id AND revision = @revision
RETURNING *;

-- name: ListServerDeploymentWorkspaces :many
SELECT DISTINCT workspace_id FROM github_installation WHERE lower(account_login) = 'cheese-work';

-- name: ListLiveDeployments :many
-- Include repositories whose delivery waits have never received a deployment.
WITH repos AS (
 SELECT repo_owner, repo_name FROM github_deployment_state WHERE workspace_id = @workspace_id AND environment = 'live'
 UNION
 SELECT lower(pr.repo_owner), lower(pr.repo_name) FROM github_pull_request pr
 JOIN issue_pull_request ipr ON ipr.pull_request_id = pr.id
 JOIN issue_wakeup w ON w.issue_id = ipr.issue_id
 WHERE pr.workspace_id = @workspace_id AND w.enabled AND w.condition ->> 'type' = 'deployed'
 AND w.condition ->> 'environment' = 'live'
)
SELECT r.repo_owner, r.repo_name, st.sha, st.deployed_at,
 CASE WHEN st.sha IS NULL THEN 'unknown' WHEN st.status_id = -1 THEN 'server'
 WHEN st.status_id = 0 THEN 'manual' ELSE 'webhook' END::text AS source
FROM repos r LEFT JOIN github_deployment_state st ON st.workspace_id = @workspace_id
 AND st.repo_owner = r.repo_owner AND st.repo_name = r.repo_name AND st.environment = 'live'
ORDER BY r.repo_owner, r.repo_name;
