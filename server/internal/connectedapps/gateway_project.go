package connectedapps

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var errRunProjectUnavailable = errors.New("connectedapps: run project unavailable")

func (s *Service) checkRunProjects(ctx context.Context, task db.AgentTaskQueue, agent db.Agent) (pgtype.UUID, error) {
	var projectID pgtype.UUID
	projects, err := projectaccess.TaskProjects(ctx, s.q, task)
	if err != nil {
		return projectID, err
	}
	principals := projectaccess.RunPrincipals(task, agent.OwnerID)
	if task.ChatSessionID.Valid && !task.IssueID.Valid {
		chat, err := s.q.GetChatSessionInWorkspace(ctx, db.GetChatSessionInWorkspaceParams{ID: task.ChatSessionID, WorkspaceID: agent.WorkspaceID})
		if err != nil {
			return projectID, err
		}
		if chat.ProjectID.Valid {
			projects = append(projects, chat.ProjectID)
			principals = append(principals, chat.CreatorID)
		}
	}
	if len(projects) == 0 {
		return projectID, nil
	}
	allowed, err := projectaccess.RunMayRead(ctx, s.q, agent.WorkspaceID, projectaccess.RunReads{ProjectIDs: projects}, principals...)
	if err != nil {
		return projectID, err
	}
	if !allowed {
		return projectID, errRunProjectUnavailable
	}
	seen := make(map[pgtype.UUID]struct{}, len(projects))
	for _, id := range projects {
		if _, ok := seen[id]; ok {
			continue
		}
		if _, err := s.q.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{ID: id, WorkspaceID: agent.WorkspaceID}); err != nil {
			return projectID, err
		}
		seen[id] = struct{}{}
	}
	if len(seen) == 1 {
		projectID = projects[0]
	}
	return projectID, nil
}

func (s *Service) connectorAvailable(ctx context.Context, workspaceID, projectID pgtype.UUID, slug string) bool {
	app, ok := s.RemoteApp(slug)
	if !ok || app.connector == nil {
		return true
	}
	if !projectID.Valid || !app.connector.RunReadable || !app.ServesWorkspace(util.UUIDToString(workspaceID)) {
		return false
	}
	linked, err := s.q.GetConnectorProject(ctx, db.GetConnectorProjectParams{WorkspaceID: workspaceID, Slug: slug})
	return err == nil && linked == projectID
}
