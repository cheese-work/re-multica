package handler

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type projectRepoApprovalChange struct {
	workspaceRepoRef
	ProjectID string `json:"project_id"`
}

func projectRepoApprovalTarget(p db.AgentConfigProposal) pgtype.UUID {
	if p.Operation.String != workspaceRepoAddOperation {
		return pgtype.UUID{}
	}
	var changes []projectRepoApprovalChange
	if json.Unmarshal(p.Changes, &changes) != nil || len(changes) != 1 {
		return pgtype.UUID{}
	}
	target, _ := util.ParseUUID(changes[0].ProjectID)
	return target
}

// The existing repository approval card can attach a registry-approved repo to
// a project. The project target is set only by a verified token-scope refusal.
func (h *Handler) proposeProjectRepoApproval(ctx context.Context, task db.AgentTaskQueue, issue db.Issue, source pgtype.UUID, owner, repo string) error {
	generation := configApprovalGeneration()
	if generation == "" || !task.OriginatorUserID.Valid {
		return nil
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	workspace, err := q.LockWorkspaceForRepoApproval(ctx, issue.WorkspaceID)
	if err != nil || !canProposeWorkspaceRepo(ctx, q, workspace.ID, task.OriginatorUserID) {
		return err
	}

	current, err := q.GetAgentTaskInWorkspace(ctx, db.GetAgentTaskInWorkspaceParams{ID: task.ID, WorkspaceID: workspace.ID})
	if err != nil || current.Status != "running" || current.IssueID != issue.ID || current.ClaimedProjectID != issue.ProjectID {
		return err
	}
	// Keep the destination and notice stable until the proposal is saved.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM issue WHERE id=$1 FOR SHARE`, issue.ID); err != nil {
		return err
	}
	latest, err := q.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: issue.ID, WorkspaceID: workspace.ID})
	if err != nil || latest.ProjectID != issue.ProjectID {
		return err
	}
	comment, err := q.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{WorkspaceID: workspace.ID, ID: source})
	if err != nil || comment.DeletedAt.Valid || comment.IssueID != issue.ID || comment.AuthorType != "system" {
		return err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM agent_config_proposal
		WHERE workspace_id=$1 AND source_kind='comment' AND source_id=$2 AND operation=$3)`,
		workspace.ID, source, workspaceRepoAddOperation).Scan(&exists); err != nil || exists {
		return err
	}

	for _, entry := range parseWorkspaceRepos(workspace.Repos) {
		o, n, valid := parseGitHubOwnerRepo(entry.URL)
		if !valid || o != owner || n != repo || !validProposalRepoURL(entry.URL) {
			continue
		}
		changes, err := json.Marshal([]projectRepoApprovalChange{{
			workspaceRepoRef: workspaceRepoRef{URL: entry.URL, SparsePaths: entry.SparsePaths}, ProjectID: uuidToString(issue.ProjectID),
		}})
		if err != nil {
			return err
		}
		p, err := q.CreateAgentConfigProposal(ctx, db.CreateAgentConfigProposalParams{
			WorkspaceID: workspace.ID, RequesterAgentID: current.AgentID, TaskID: current.ID,
			SourceKind: "comment", SourceID: source, RequestKey: "project-repo:" + uuidToString(source),
			InputDigest: sha256Hex(string(changes)), Changes: changes,
			Reason: "A repository is unavailable to this run in the issue's project.", BeforeHash: sha256Hex(string(workspace.Repos)),
			Operation:          pgtype.Text{String: workspaceRepoAddOperation, Valid: true},
			ExpiresAt:          pgtype.Timestamptz{Time: time.Now().Add(24 * time.Hour), Valid: true},
			ApprovalGeneration: pgtype.Text{String: generation, Valid: true},
		})
		if err != nil {
			return err
		}
		var notices inbox.Deferred
		if err := deliverConfigApproval(ctx, q, &notices, p, current); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		notices.Flush(h.Bus)
		return nil
	}
	return nil
}

var errProjectRepoApprovalStale = errors.New("project repository proposal is no longer current")

func checkProjectRepoApproval(ctx context.Context, q *db.Queries, workspace, projectID pgtype.UUID, repo string) (db.Project, error) {
	project, err := q.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{WorkspaceID: workspace, ID: projectID})
	if err != nil || project.ArchivedAt.Valid {
		return db.Project{}, errProjectRepoApprovalStale
	}
	rows, err := q.ListProjectResourcesInWorkspace(ctx, db.ListProjectResourcesInWorkspaceParams{
		ProjectID: projectID, WorkspaceID: workspace,
	})
	if err != nil {
		return db.Project{}, err
	}
	_, repos := projectResourcesForClaim(rows)
	owner, name, valid := parseGitHubOwnerRepo(repo)
	if !valid || managedRepoTokenAllows(repos, owner, name) {
		return project, errProjectRepoApprovalStale
	}
	return project, nil
}

func appendApprovedProjectRepo(ctx context.Context, q *db.Queries, project db.Project, member db.Member, repo workspaceRepoRef) (db.ProjectResource, error) {
	ref, err := json.Marshal(githubRepoRef{URL: repo.URL, SparsePaths: repo.SparsePaths})
	if err != nil {
		return db.ProjectResource{}, err
	}
	position, err := q.CountProjectResources(ctx, project.ID)
	if err != nil {
		return db.ProjectResource{}, err
	}
	resource, err := q.CreateProjectResource(ctx, db.CreateProjectResourceParams{
		ProjectID: project.ID, WorkspaceID: project.WorkspaceID, ResourceType: "github_repo",
		ResourceRef: ref, Position: int32(position), CreatedBy: member.UserID,
	})
	if err != nil {
		return db.ProjectResource{}, err
	}
	return resource, q.TouchProjectResourcesUpdatedAt(ctx, db.TouchProjectResourcesUpdatedAtParams{
		ID: project.ID, WorkspaceID: project.WorkspaceID,
	})
}

func lockProjectRepoApprovalTarget(ctx context.Context, tx pgx.Tx, workspace, project pgtype.UUID) error {
	var id pgtype.UUID
	return tx.QueryRow(ctx, `SELECT id FROM project WHERE id=$1 AND workspace_id=$2 FOR UPDATE NOWAIT`, project, workspace).Scan(&id)
}
