package handler

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/draftcapacity"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) managedDraftInventory(ctx context.Context, ws db.Workspace, scope draftcapacity.Scope,
	ref draftcapacity.Ref, pending []draftcapacity.Pending,
) (draftcapacity.Inventory, error) {
	client := h.githubQuotaClient()
	if !client.Enabled() {
		return draftcapacity.Inventory{}, draftcapacity.ErrInventory
	}
	resources, err := h.Queries.ListProjectResourcesInWorkspace(ctx, db.ListProjectResourcesInWorkspaceParams{
		WorkspaceID: ws.ID, ProjectID: parseUUID(scope.Project.String()),
	})
	if err != nil {
		return draftcapacity.Inventory{}, err
	}
	_, projectRepos := projectResourcesForClaim(resources)
	repos := map[string]struct{}{strings.ToLower(ref.Repo): {}}
	resourceCount := 0
	for _, resource := range resources {
		if resource.ResourceType == "github_repo" {
			resourceCount++
		}
	}
	if resourceCount != len(projectRepos) {
		return draftcapacity.Inventory{}, fmt.Errorf("%w: malformed project repository resource", draftcapacity.ErrInventory)
	}
	for _, resource := range projectRepos {
		owner, name, ok := parseGitHubOwnerRepo(resource.URL)
		if !ok {
			return draftcapacity.Inventory{}, fmt.Errorf("%w: invalid project repository URL", draftcapacity.ErrInventory)
		}
		repos[strings.ToLower(owner+"/"+name)] = struct{}{}
	}
	rows, err := h.DB.Query(ctx, `
		SELECT DISTINCT lower(pr.repo_owner || '/' || pr.repo_name)
		FROM issue i
		JOIN issue_pull_request link ON link.issue_id = i.id
		JOIN github_pull_request pr ON pr.id = link.pull_request_id AND pr.workspace_id = i.workspace_id
		WHERE i.workspace_id = $1 AND i.project_id = $2
		UNION
		SELECT repo FROM draft_pr_reservation WHERE workspace_id = $1 AND project_id = $2`, scope.Workspace, scope.Project)
	if err != nil {
		return draftcapacity.Inventory{}, err
	}
	for rows.Next() {
		var repo string
		if err := rows.Scan(&repo); err != nil {
			rows.Close()
			return draftcapacity.Inventory{}, err
		}
		repos[repo] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return draftcapacity.Inventory{}, err
	}
	installs, err := h.Queries.ListGitHubInstallationsByWorkspace(ctx, ws.ID)
	if err != nil {
		return draftcapacity.Inventory{}, err
	}
	installationByOwner := make(map[string]int64)
	for _, install := range installs {
		owner := strings.ToLower(install.AccountLogin)
		if previous, ok := installationByOwner[owner]; ok && previous != install.InstallationID {
			installationByOwner[owner] = 0
		} else {
			installationByOwner[owner] = install.InstallationID
		}
	}
	sources := make([]draftcapacity.Repository, 0, len(repos))
	for repo := range repos {
		owner, name, ok := strings.Cut(repo, "/")
		if !ok || !validGitHubName(owner) || !validGitHubName(name) || installationByOwner[owner] <= 0 {
			return draftcapacity.Inventory{}, fmt.Errorf("%w: missing repository scope or installation for %s", draftcapacity.ErrInventory, repo)
		}
		sources = append(sources, draftcapacity.Repository{Owner: owner, Name: name, Installation: installationByOwner[owner]})
	}
	return draftcapacity.ReadInventory(ctx, client, scope.Project, sources, pending,
		func(ctx context.Context, repo draftcapacity.Repository, ids []int32) (map[int32][]uuid.UUID, error) {
			return h.draftProjectLinks(ctx, scope, repo, ids)
		})
}

func (h *Handler) draftProjectLinks(ctx context.Context, scope draftcapacity.Scope, repo draftcapacity.Repository, ids []int32) (map[int32][]uuid.UUID, error) {
	rows, err := h.DB.Query(ctx, `
		SELECT DISTINCT pr.pr_number, coalesce(i.project_id, '00000000-0000-0000-0000-000000000000'::uuid)
		FROM github_pull_request pr
		JOIN issue_pull_request link ON link.pull_request_id = pr.id
		JOIN issue i ON i.id = link.issue_id AND i.workspace_id = pr.workspace_id
		WHERE pr.workspace_id = $1 AND lower(pr.repo_owner) = $2 AND lower(pr.repo_name) = $3
		  AND pr.pr_number = ANY($4::int[])
		UNION
		SELECT pr_number, project_id FROM draft_pr_reservation
		WHERE workspace_id = $1 AND repo = $2 || '/' || $3 AND pr_number = ANY($4::int[])`,
		scope.Workspace, repo.Owner, repo.Name, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int32][]uuid.UUID)
	for rows.Next() {
		var number int32
		var project uuid.UUID
		if err := rows.Scan(&number, &project); err != nil {
			return nil, err
		}
		out[number] = append(out[number], project)
	}
	return out, rows.Err()
}
