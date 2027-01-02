package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var issueRepoURL = regexp.MustCompile(`(?i)https?://[^\s<>\x60"'()\[\]]+`)

func checkIssueProjectMove(ctx context.Context, q *db.Queries, issue db.Issue, target pgtype.UUID, move issueProjectMove) error {
	workspace := issue.WorkspaceID
	if move.source == target {
		return nil
	}
	if !target.Valid {
		return nil
	}
	githubPRs, err := q.ListPullRequestsByIssue(ctx, issue.ID)
	if err != nil {
		return err
	}
	vcsPRs, err := q.ListVCSPullRequestsByIssue(ctx, issue.ID)
	if err != nil {
		return err
	}
	keys := make(map[string]bool)
	for _, pr := range githubPRs {
		keys["github.com/"+strings.ToLower(pr.RepoOwner+"/"+pr.RepoName)] = true
	}
	for _, pr := range vcsPRs {
		if link, err := url.Parse(pr.HtmlUrl); err == nil && link.Host != "" {
			keys[strings.ToLower(link.Host)+"/"+pr.RepoOwner+"/"+pr.RepoName] = true
		}
	}
	// An explicit repository URL in a brief can predate the first PR.
	// Match it against the source project's resources so incidental links
	// in an issue do not prevent a move.
	if move.source.Valid && issueRepoURL.MatchString(issue.Description.String) {
		source, err := q.ListProjectResourcesInWorkspace(ctx, db.ListProjectResourcesInWorkspaceParams{
			ProjectID: move.source, WorkspaceID: workspace,
		})
		if err != nil {
			return err
		}
		_, sourceRepos := projectResourcesForClaim(source)
		configured := make(map[string]bool, len(sourceRepos))
		for _, repo := range sourceRepos {
			configured[projectMoveRepositoryKey(repo.URL)] = true
		}
		for _, raw := range issueRepoURL.FindAllString(issue.Description.String, -1) {
			key := projectMoveRepositoryKey(strings.TrimRight(raw, ".,;"))
			if key != "" && configured[key] {
				keys[key] = true
			}
		}
	}
	if len(keys) == 0 {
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
	var names, missing []string
	for key := range keys {
		if !available[key] {
			missing = append(missing, key)
			names = append(names, strings.TrimPrefix(key, "github.com/"))
		}
	}
	if len(names) == 0 || (move.repositoryLossConfirmed && !move.machine) {
		return nil
	}
	slices.Sort(names)
	message := fmt.Sprintf("Moving this issue would leave its runs without access to %s. Ask a project manager to add the repositories to the destination project's Resources.", strings.Join(names, ", "))
	if move.machine {
		slices.Sort(missing)
		message += projectMoveCreateHints(ctx, q, workspace, missing, move)
		return &projectAudienceError{http.StatusForbidden, "project_repository_access_required", message}
	}
	return &projectAudienceError{http.StatusConflict, "project_repository_confirmation_required", message + " Confirm the move to continue."}
}

// Guidance is best-effort. Failed registry or visibility reads leave the
// existing denial intact.
func projectMoveCreateHints(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, missing []string, move issueProjectMove) string {
	workspace, err := q.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return ""
	}
	registry := parseWorkspaceRepos(workspace.Repos)
	if len(registry) == 0 {
		return ""
	}
	registered := make(map[string]string)
	for _, key := range missing {
		path, github := strings.CutPrefix(key, "github.com/")
		owner, name, ok := strings.Cut(path, "/")
		if github && ok && validGitHubName(owner) && validGitHubName(name) && managedRepoTokenAllows(registry, owner, name) {
			registered[key] = name
		}
	}
	if len(registered) == 0 {
		return ""
	}
	hidden, err := move.hiddenProjects(workspaceID)
	if err != nil {
		return ""
	}
	projects, err := q.ListProjects(ctx, db.ListProjectsParams{WorkspaceID: workspaceID})
	if err != nil {
		return ""
	}
	for _, project := range projects {
		if !hidden.CanSeeProject(project.ID) {
			continue
		}
		rows, err := q.ListProjectResourcesInWorkspace(ctx, db.ListProjectResourcesInWorkspaceParams{
			WorkspaceID: workspaceID, ProjectID: project.ID,
		})
		if err != nil {
			return ""
		}
		_, repos := projectResourcesForClaim(rows)
		for _, repo := range repos {
			delete(registered, projectMoveRepositoryKey(repo.URL))
		}
		if len(registered) == 0 {
			return ""
		}
	}
	var hints strings.Builder
	for _, key := range missing {
		if name, ok := registered[key]; ok {
			fmt.Fprintf(&hints, " Create the project %s with: multica project create --title '%s' --repo 'https://%s'.", name, name, key)
		}
	}
	return hints.String()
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
