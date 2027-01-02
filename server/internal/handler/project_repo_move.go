package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func checkIssueProjectMove(ctx context.Context, q *db.Queries, workspace, issue, target pgtype.UUID, move issueProjectMove) error {
	if move.source == target {
		return nil
	}
	if err := checkProjectMove(ctx, q, workspace, move.source, target, move.approval); err != nil {
		return err
	}
	if !target.Valid {
		return nil
	}
	githubPRs, err := q.ListPullRequestsByIssue(ctx, issue)
	if err != nil {
		return err
	}
	vcsPRs, err := q.ListVCSPullRequestsByIssue(ctx, issue)
	if err != nil {
		return err
	}
	if len(githubPRs) == 0 && len(vcsPRs) == 0 {
		return nil
	}

	rows, err := q.ListProjectResourcesInWorkspace(ctx, db.ListProjectResourcesInWorkspaceParams{
		ProjectID: target, WorkspaceID: workspace,
	})
	if err != nil {
		return err
	}
	_, repos := projectResourcesForClaim(rows)
	available := make(map[string]bool, len(repos))
	for _, repo := range repos {
		available[projectMoveRepositoryKey(repo.URL)] = true
	}
	missing := make(map[string]bool)
	for _, pr := range githubPRs {
		key := "github.com/" + strings.ToLower(pr.RepoOwner+"/"+pr.RepoName)
		if !available[key] {
			missing[key] = true
		}
	}
	for _, pr := range vcsPRs {
		if link, err := url.Parse(pr.HtmlUrl); err == nil && link.Host != "" {
			key := strings.ToLower(link.Host) + "/" + pr.RepoOwner + "/" + pr.RepoName
			if !available[key] {
				missing[key] = true
			}
		}
	}
	if len(missing) == 0 || (move.repositoryLossConfirmed && !move.machine) {
		return nil
	}
	names := make([]string, 0, len(missing))
	for name := range missing {
		names = append(names, strings.TrimPrefix(name, "github.com/"))
	}
	slices.Sort(names)
	message := fmt.Sprintf("Moving this issue would leave its runs without access to %s. Ask a project manager to add the repositories to the destination project's Resources.", strings.Join(names, ", "))
	if move.machine {
		return &projectAudienceError{http.StatusForbidden, "project_repository_access_required", message}
	}
	return &projectAudienceError{http.StatusConflict, "project_repository_confirmation_required", message + " Confirm the move to continue."}
}

func projectMoveRepositoryKey(raw string) string {
	if owner, repo, ok := parseGitHubOwnerRepo(raw); ok {
		return "github.com/" + owner + "/" + repo
	}
	if !strings.Contains(raw, "://") {
		host, path, ok := strings.Cut(raw, ":")
		if !ok {
			return ""
		}
		raw = "ssh://" + host + "/" + path
	}
	link, err := url.Parse(raw)
	if err != nil || link.Host == "" {
		return ""
	}
	return strings.ToLower(link.Host) + "/" + strings.TrimSuffix(strings.Trim(link.Path, "/"), ".git")
}
