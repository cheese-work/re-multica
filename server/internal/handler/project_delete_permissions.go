package handler

import (
	"net/http"

	"github.com/multica-ai/multica/server/internal/capability"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// requireProjectDeletion mirrors requireIssueDeletion before any cleanup starts.
// Unknown creators (including pre-migration projects) grant no creator rights.
// Agent requests never inherit their token user's role or agent ownership.
func (h *Handler) requireProjectDeletion(w http.ResponseWriter, r *http.Request, project db.Project) bool {
	actorType, actorID, canDeleteAny, ok := h.resolveDeletionActor(w, r, project.WorkspaceID, "project", capability.ProjectDeleteAny)
	if !ok {
		return false
	}
	if canDeleteAny {
		return true
	}
	if project.CreatorType.Valid && project.CreatorID.Valid {
		if project.CreatorType.String == actorType && uuidToString(project.CreatorID) == actorID {
			return true
		}
		if actorType == "member" && project.CreatorType.String == "agent" {
			agent, err := h.Queries.GetAgent(r.Context(), project.CreatorID)
			if err == nil && agent.WorkspaceID == project.WorkspaceID && uuidToString(agent.OwnerID) == actorID {
				return true
			}
		}
	}
	writeError(w, http.StatusForbidden, "project deletion is restricted to its creator, the creating agent's owner, and workspace owners or admins")
	return false
}
