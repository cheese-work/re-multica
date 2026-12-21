-- name: ListUndeployedMergedPullRequests :many
-- Recently merged pull requests in one repository, linked to an issue and not
-- yet marked deployed to the environment (RC-308). Bounded so a deployment
-- checks at most a page of them.
SELECT pr.id, pr.installation_id, pr.repo_owner, pr.repo_name, pr.pr_number
FROM github_pull_request pr
WHERE pr.workspace_id = @workspace_id
  AND lower(pr.repo_owner) = lower(@repo_owner::text) AND lower(pr.repo_name) = lower(@repo_name::text)
  AND pr.state = 'merged'
  AND COALESCE(pr.merged_at, pr.pr_updated_at) > now() - interval '30 days'
  AND pr.deployments -> @environment::text IS NULL
  AND EXISTS (SELECT 1 FROM issue_pull_request ipr WHERE ipr.pull_request_id = pr.id)
ORDER BY COALESCE(pr.merged_at, pr.pr_updated_at) DESC
LIMIT 50;

-- name: MarkPullRequestDeployed :execrows
-- The first deployment that contains the merge wins; later ones change nothing.
UPDATE github_pull_request
SET deployments = deployments || jsonb_build_object(@environment::text,
    jsonb_build_object('sha', @deployed_sha::text, 'merge_sha', @merge_sha::text, 'at', now()))
WHERE id = @id AND deployments -> @environment::text IS NULL;
