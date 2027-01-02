package handler

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) noteProjectRepoScopeDenial(ctx context.Context, workspace, projectID pgtype.UUID, task db.AgentTaskQueue, owner, repo string) {
	if !projectID.Valid || !task.IssueID.Valid {
		return
	}
	issue, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: task.IssueID, WorkspaceID: workspace})
	if err != nil || issue.ProjectID != projectID {
		return
	}
	project, err := h.Queries.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{ID: projectID, WorkspaceID: workspace})
	if err != nil {
		return
	}
	name := escapeMarkdownInline(strings.Join(strings.Fields(project.Title), " "))
	content := fmt.Sprintf("Repository `%s/%s` is unavailable to runs in **%s**. A workspace owner with access to this project can approve the attachment or add it under Resources, then start a fresh run.", owner, repo, name)
	// Repeated token requests, including later runs, share one notice and card.
	id := uuid.NewSHA1(uuid.UUID(issue.ID.Bytes), []byte("project-repo-scope:"+uuidToString(projectID)+":"+owner+"/"+repo))
	source := pgtype.UUID{Bytes: id, Valid: true}
	if err := h.noteIssueNotice(ctx, issue, content, pgtype.UUID{}, source); err != nil {
		return
	}
	if err := h.proposeProjectRepoApproval(ctx, task, issue, source, owner, repo); err != nil {
		slog.WarnContext(ctx, "could not stage project repository approval", "issue_id", uuidToString(issue.ID), "error", err)
	}
}
