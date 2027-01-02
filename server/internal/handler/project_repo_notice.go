package handler

import (
	"context"
	"fmt"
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
	content := fmt.Sprintf("Repository `%s/%s` is unavailable to runs in **%s**. Ask a project manager to add it under Resources, then start a fresh run.", owner, repo, name)
	// Repeated token requests by the same run use the same notice.
	id := uuid.NewSHA1(uuid.UUID(task.ID.Bytes), []byte("project-repo-scope:"+owner+"/"+repo))
	_ = h.noteIssueNotice(ctx, issue, content, pgtype.UUID{}, pgtype.UUID{Bytes: id, Valid: true})
}
