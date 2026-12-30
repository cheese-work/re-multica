package handler

import (
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type projectAccessMapPerson struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type projectAccessMapResponse struct {
	ProjectID string                    `json:"project_id"`
	Name      string                    `json:"name"`
	ViewerID  string                    `json:"viewer_id"`
	ViewAs    *string                   `json:"view_as"`
	CanViewAs bool                      `json:"can_view_as"`
	People    []projectAccessMapPerson  `json:"people"`
	Sources   []ProjectResourceResponse `json:"sources"`
}

// GetProjectAccessMap shows the people and sources in a private project the
// signed-in viewer can see. A preview requires both people to belong to it.
func (h *Handler) GetProjectAccessMap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !middleware.IsPrimaryLoginSession(r.Context()) || isMachineCredentialActor(r) {
		writeError(w, http.StatusForbidden, "this needs a signed-in session")
		return
	}
	project, ok := h.loadVisibleProject(w, r)
	if !ok {
		return
	}
	if project.Visibility != projectaccess.VisibilityPrivate {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}

	workspaceID := uuidToString(project.WorkspaceID)
	viewer, ok := h.workspaceMember(w, r, workspaceID)
	if !ok {
		return
	}

	var target pgtype.UUID
	canViewAs := capability.Can(viewer.Role, capability.ProjectAccessManage, capability.Resource{Visible: true, Listed: true})
	if raw := r.URL.Query().Get("view_as"); raw != "" {
		if !canViewAs {
			writeError(w, http.StatusForbidden, "only workspace owners and admins can preview access")
			return
		}
		target, ok = parseUUIDOrBadRequest(w, raw, "view as user")
		if !ok {
			return
		}
	}

	ctx := r.Context()
	members, err := h.Queries.ListProjectMembers(ctx, db.ListProjectMembersParams{
		ProjectID: project.ID, WorkspaceID: project.WorkspaceID,
	})
	if err != nil {
		writeProjectAccessError(w, r, workspaceID, err)
		return
	}
	resp := projectAccessMapResponse{
		ProjectID: uuidToString(project.ID), Name: project.Title, ViewerID: uuidToString(viewer.UserID),
		CanViewAs: canViewAs, ViewAs: uuidToPtr(target),
		People: make([]projectAccessMapPerson, 0, len(members)), Sources: []ProjectResourceResponse{},
	}
	viewerInRoom, targetInRoom := false, !target.Valid
	for _, member := range members {
		viewerInRoom = viewerInRoom || member.UserID == viewer.UserID
		targetInRoom = targetInRoom || member.UserID == target
		resp.People = append(resp.People, projectAccessMapPerson{
			ID: uuidToString(member.UserID), Name: member.UserName,
		})
	}
	if !viewerInRoom || !targetInRoom {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}

	resources, err := h.Queries.ListProjectResourcesInWorkspace(ctx, db.ListProjectResourcesInWorkspaceParams{
		ProjectID: project.ID, WorkspaceID: project.WorkspaceID,
	})
	if err != nil {
		writeProjectAccessError(w, r, workspaceID, err)
		return
	}
	for _, resource := range resources {
		switch resource.ResourceType {
		case "github_repo", "local_directory":
			resp.Sources = append(resp.Sources, projectResourceToResponse(resource))
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
