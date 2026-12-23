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
-- Merged pull requests that an enabled deployed wait depends on and whose
-- answer is not for their repository's latest deployment, skipping those
-- checked since the sweep began, least recently checked first.
SELECT * FROM (
    SELECT DISTINCT pr.id, pr.installation_id, pr.repo_owner, pr.repo_name, pr.pr_number, st.environment, st.sha,
        COALESCE((pr.deployments -> st.environment ->> 'checked_at')::timestamptz, '-infinity'::timestamptz)::timestamptz AS checked_at
    FROM issue_wakeup w
    JOIN issue_pull_request ipr ON ipr.issue_id = w.issue_id
    JOIN github_pull_request pr ON pr.id = ipr.pull_request_id AND pr.state = 'merged'
    JOIN github_deployment_state st ON st.workspace_id = pr.workspace_id AND st.repo_owner = lower(pr.repo_owner)
        AND st.repo_name = lower(pr.repo_name) AND st.environment = w.condition ->> 'environment'
    WHERE w.enabled AND w.condition ->> 'type' = 'deployed'
      AND (pr.deployments -> st.environment ->> 'sha') IS DISTINCT FROM st.sha
) pending
WHERE pending.checked_at < @sweep_started_at::timestamptz
ORDER BY pending.checked_at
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
