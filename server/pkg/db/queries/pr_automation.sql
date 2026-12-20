-- =====================
-- PR auto-complete (MUL-7429)
-- =====================

-- name: GetIssuePRAutoCompleteDisabled :one
SELECT EXISTS (
    SELECT 1 FROM issue_pr_automation
    WHERE issue_id = $1 AND auto_complete_disabled
)::boolean AS disabled;

-- name: SetIssuePRAutoCompleteDisabled :exec
INSERT INTO issue_pr_automation (
    issue_id, workspace_id, auto_complete_disabled, updated_by_type, updated_by_id
) VALUES (
    $1, $2, $3, sqlc.narg('updated_by_type'), sqlc.narg('updated_by_id')
)
ON CONFLICT (issue_id) DO UPDATE SET
    auto_complete_disabled = EXCLUDED.auto_complete_disabled,
    updated_by_type = EXCLUDED.updated_by_type,
    updated_by_id = EXCLUDED.updated_by_id,
    updated_at = now();

-- name: IsPullRequestExcludedFromIssue :one
SELECT EXISTS (
    SELECT 1 FROM issue_pull_request_exclusion
    WHERE issue_id = $1 AND pull_request_id = $2
)::boolean AS excluded;

-- name: ExcludePullRequestFromIssue :exec
INSERT INTO issue_pull_request_exclusion (
    issue_id, pull_request_id, workspace_id, excluded_by_type, excluded_by_id
) VALUES (
    $1, $2, $3, sqlc.narg('excluded_by_type'), sqlc.narg('excluded_by_id')
)
ON CONFLICT (issue_id, pull_request_id) DO UPDATE SET
    excluded_by_type = EXCLUDED.excluded_by_type,
    excluded_by_id = EXCLUDED.excluded_by_id,
    created_at = now();

-- name: DeletePullRequestExclusion :exec
DELETE FROM issue_pull_request_exclusion
WHERE issue_id = $1 AND pull_request_id = $2;

-- name: ListIssueLinkedPullRequestStates :many
-- Every PR linked to the issue across GitHub and self-hosted providers, for
-- the merge decision. Ordered by number so reasons read stably.
SELECT pr.id, 'github'::text AS provider, pr.pr_number, pr.state
FROM github_pull_request pr
JOIN issue_pull_request ipr ON ipr.pull_request_id = pr.id
WHERE ipr.issue_id = $1
UNION ALL
SELECT pr.id, pr.provider AS provider, pr.pr_number, pr.state
FROM vcs_pull_request pr
JOIN issue_vcs_pull_request ipr ON ipr.pull_request_id = pr.id
WHERE ipr.issue_id = $1
ORDER BY pr_number;

-- name: MoveIssueFromPullRequests :one
-- Conditional status write for the PR merge automation. It lands only if the
-- issue is still in the status the decision saw (two merges racing move it
-- once), is not already in the target, and the linked PRs are still all merged
-- when the write runs (a PR linked between the decision and this statement
-- keeps the issue where it is). Repositions and clears a duplicate mark like
-- UpdateIssueStatus does; the target is never cancelled.
UPDATE issue AS i SET
    status = sqlc.arg('target_status')::text,
    duplicate_of_issue_id = NULL,
    position = (
        SELECT COALESCE(MIN(target.position), 0) - 1
        FROM issue AS target
        WHERE target.workspace_id = i.workspace_id
          AND target.status = sqlc.arg('target_status')::text
    ),
    revision = i.revision + 1,
    last_activity_at = GREATEST(COALESCE(i.last_activity_at, i.updated_at), now()),
    updated_at = now()
WHERE i.id = $1
  AND i.workspace_id = $2
  AND i.status = sqlc.arg('expected_status')::text
  AND i.status <> sqlc.arg('target_status')::text
  AND EXISTS (
      SELECT 1 FROM issue_pull_request ipr WHERE ipr.issue_id = i.id
      UNION ALL
      SELECT 1 FROM issue_vcs_pull_request ipr WHERE ipr.issue_id = i.id
  )
  AND NOT EXISTS (
      SELECT 1 FROM issue_pull_request ipr
      JOIN github_pull_request pr ON pr.id = ipr.pull_request_id
      WHERE ipr.issue_id = i.id AND pr.state <> 'merged'
  )
  AND NOT EXISTS (
      SELECT 1 FROM issue_vcs_pull_request ipr
      JOIN vcs_pull_request pr ON pr.id = ipr.pull_request_id
      WHERE ipr.issue_id = i.id AND pr.state <> 'merged'
  )
RETURNING i.*;

-- name: ListOpenClosingPullRequests :many
-- Open linked PRs whose title or body closes the issue ("Closes MUL-1"),
-- across GitHub and self-hosted providers. A done-category status is refused
-- while any is listed. Drafts and links without a closing keyword are left
-- out. Ordered by number so the refusal reads stably.
SELECT pr.id, 'github'::text AS provider, pr.repo_owner, pr.repo_name, pr.pr_number, pr.title, pr.html_url
FROM github_pull_request pr
JOIN issue_pull_request ipr ON ipr.pull_request_id = pr.id
WHERE ipr.issue_id = $1 AND ipr.close_intent AND pr.state = 'open'
UNION ALL
SELECT pr.id, pr.provider AS provider, pr.repo_owner, pr.repo_name, pr.pr_number, pr.title, pr.html_url
FROM vcs_pull_request pr
JOIN issue_vcs_pull_request ipr ON ipr.pull_request_id = pr.id
WHERE ipr.issue_id = $1 AND ipr.close_intent AND pr.state = 'open'
ORDER BY pr_number;

-- name: SyncGitHubPullRequestCloseIntent :exec
-- Marks the links whose issue the PR's current title or body closes and clears
-- the rest, so an edit that drops the keyword clears it. Only the close guard
-- reads close_intent; the merge automation does not.
UPDATE issue_pull_request
SET close_intent = issue_id = ANY(sqlc.arg('closing_issue_ids')::uuid[])
WHERE pull_request_id = sqlc.arg('pull_request_id')
  AND close_intent IS DISTINCT FROM (issue_id = ANY(sqlc.arg('closing_issue_ids')::uuid[]));

-- name: SyncVCSPullRequestCloseIntent :exec
-- SyncGitHubPullRequestCloseIntent for self-hosted providers.
UPDATE issue_vcs_pull_request
SET close_intent = issue_id = ANY(sqlc.arg('closing_issue_ids')::uuid[])
WHERE pull_request_id = sqlc.arg('pull_request_id')
  AND close_intent IS DISTINCT FROM (issue_id = ANY(sqlc.arg('closing_issue_ids')::uuid[]));

-- name: RefreshGitHubPullRequestCloseIntent :exec
-- With automatic linking off, keeps close_intent on the PR's existing links in
-- step with its text: true where the PR closes the linked issue's number,
-- false otherwise. With keep_closing, intent is only raised, never cleared.
-- No link is added or removed. Runs in the PR upsert's transaction.
UPDATE issue_pull_request AS ipr
SET close_intent = i.number = ANY(sqlc.arg('closing_numbers')::int[])
FROM issue AS i
WHERE ipr.pull_request_id = sqlc.arg('pull_request_id')
  AND i.id = ipr.issue_id
  AND i.workspace_id = sqlc.arg('workspace_id')
  AND ipr.close_intent IS DISTINCT FROM (i.number = ANY(sqlc.arg('closing_numbers')::int[]))
  AND (i.number = ANY(sqlc.arg('closing_numbers')::int[]) OR NOT sqlc.arg('keep_closing')::boolean);

-- name: LockGitHubPullRequest :one
-- Locks the mirrored PR row before a refresh-carrying upsert and returns the
-- stored updated_at, so a delivery that ties it is known while the lock holds.
SELECT pr_updated_at FROM github_pull_request
WHERE workspace_id = $1 AND repo_owner = $2 AND repo_name = $3 AND pr_number = $4
FOR UPDATE;
