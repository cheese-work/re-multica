-- Transition evidence gate, deployment rule (RC-342).

-- name: SetPullRequestDeliveryClass :exec
-- Records a classification attempt; without delivery_class it failed. A stored
-- class is never overwritten.
UPDATE github_pull_request
SET delivery_class = COALESCE(delivery_class, sqlc.narg(delivery_class)::text), delivery_class_attempted_at = now()
WHERE id = @id;

-- name: ClaimUnclassifiedPullRequests :many
-- The sweep's next batch to classify: merged pull requests with no class on open
-- issues in gated workspaces, not tried within the hour, longest waiting first.
-- Claiming records the attempt, so servers do not try the same one twice.
WITH due AS (
    SELECT pr.id FROM workspace w
    JOIN github_pull_request pr ON pr.workspace_id = w.id AND pr.state = 'merged'
        AND pr.delivery_class IS NULL AND pr.installation_id <> 0
    WHERE w.settings -> 'transition_evidence_gate' -> 'enabled' = 'true'::jsonb
        AND COALESCE(NULLIF(lower(w.settings -> 'transition_evidence_gate' ->> 'repository'), ''),
            lower(pr.repo_owner || '/' || pr.repo_name)) = lower(pr.repo_owner || '/' || pr.repo_name)
        AND (pr.delivery_class_attempted_at IS NULL OR pr.delivery_class_attempted_at < now() - interval '1 hour')
        AND EXISTS (SELECT 1 FROM issue_pull_request ipr JOIN issue i ON i.id = ipr.issue_id
            WHERE ipr.pull_request_id = pr.id AND i.status NOT IN ('done', 'cancelled'))
    ORDER BY pr.delivery_class_attempted_at NULLS FIRST, pr.id
    LIMIT 50
    FOR UPDATE OF pr SKIP LOCKED
)
UPDATE github_pull_request pr SET delivery_class_attempted_at = now()
FROM due WHERE pr.id = due.id
RETURNING pr.*;

-- name: ListAcceptancePullRequests :many
-- An issue's linked GitHub pull requests with what acceptance asks of a merged
-- one. live_sha is the latest live deployment of its repository; checked_sha and
-- included are the deployment sweep's answer, which may be for an older one.
SELECT pr.html_url, pr.state, pr.repo_owner, pr.repo_name,
    COALESCE(pr.delivery_class, '')::text AS delivery_class,
    COALESCE(st.sha, '')::text AS live_sha,
    COALESCE(pr.deployments -> 'live' ->> 'sha', '')::text AS checked_sha,
    COALESCE((pr.deployments -> 'live' ->> 'included')::boolean, false)::boolean AS included
FROM issue_pull_request ipr
JOIN github_pull_request pr ON pr.id = ipr.pull_request_id
LEFT JOIN github_deployment_state st ON st.workspace_id = pr.workspace_id AND st.repo_owner = lower(pr.repo_owner)
    AND st.repo_name = lower(pr.repo_name) AND st.environment = 'live'
WHERE ipr.issue_id = @issue_id
ORDER BY pr.pr_created_at DESC, pr.id;

-- name: HasScopedAcceptanceRemap :one
SELECT EXISTS (
    SELECT 1 FROM issue i
    JOIN issue_pull_request ipr ON ipr.issue_id = i.id
    JOIN github_pull_request pr ON pr.id = ipr.pull_request_id
    WHERE i.workspace_id = @workspace_id AND i.project_id = ANY(@project_ids::uuid[])
        AND i.status = @from_status
        AND lower(pr.repo_owner || '/' || pr.repo_name) = lower(@repository::text)
);

-- name: ListStaleAcceptanceDeploymentChecks :many
-- ListStaleDeploymentChecks for the gate: merged pipeline and live pull requests
-- of open issues in gated workspaces, whether or not anything waits on them.
SELECT pr.id, pr.installation_id, pr.repo_owner, pr.repo_name, pr.pr_number, st.environment, st.sha,
    COALESCE((pr.deployments -> st.environment ->> 'checked_at')::timestamptz, '-infinity'::timestamptz)::timestamptz AS checked_at
FROM workspace w
JOIN github_pull_request pr ON pr.workspace_id = w.id AND pr.state = 'merged' AND pr.delivery_class IN ('pipeline', 'live')
JOIN github_deployment_state st ON st.workspace_id = pr.workspace_id AND st.repo_owner = lower(pr.repo_owner)
    AND st.repo_name = lower(pr.repo_name) AND st.environment = 'live'
WHERE w.settings -> 'transition_evidence_gate' -> 'enabled' = 'true'::jsonb
    AND COALESCE(NULLIF(lower(w.settings -> 'transition_evidence_gate' ->> 'repository'), ''),
        lower(pr.repo_owner || '/' || pr.repo_name)) = lower(pr.repo_owner || '/' || pr.repo_name)
    AND EXISTS (SELECT 1 FROM issue_pull_request ipr JOIN issue i ON i.id = ipr.issue_id
        WHERE ipr.pull_request_id = pr.id AND i.status NOT IN ('done', 'cancelled'))
    AND (pr.deployments -> st.environment ->> 'sha') IS DISTINCT FROM st.sha
    AND COALESCE((pr.deployments -> st.environment ->> 'checked_at')::timestamptz, '-infinity'::timestamptz) < @sweep_started_at::timestamptz
ORDER BY checked_at
LIMIT 50;
