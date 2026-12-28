package handler

import (
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// requireIssueDeletion checks the entire selection before cancelling runs or
// deleting any records. Owners and admins may delete any issue; members may
// delete issues they created or that agents they currently own created; an
// agent may delete only issues it created. Agent requests never inherit the
// role or ownership rights of their token's user.
func (h *Handler) requireIssueDeletion(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID, issues []db.Issue) bool {
	actorType, actorID, canDeleteAny, ok := h.resolveDeletionActor(w, r, workspaceID, "issue", capability.IssueDeleteAny)
	if !ok {
		return false
	}
	if canDeleteAny {
		return true
	}
	ownedAgents := make(map[pgtype.UUID]bool)
	for _, issue := range issues {
		if issue.CreatorType == actorType && uuidToString(issue.CreatorID) == actorID {
			continue
		}
		if actorType == "member" && issue.CreatorType == "agent" {
			owned, checked := ownedAgents[issue.CreatorID]
			if !checked {
				agent, err := h.Queries.GetAgent(r.Context(), issue.CreatorID)
				owned = err == nil && agent.WorkspaceID == workspaceID && uuidToString(agent.OwnerID) == actorID
				ownedAgents[issue.CreatorID] = owned
			}
			if owned {
				continue
			}
		}
		writeError(w, http.StatusForbidden, "issue deletion is restricted to its creator, the creating agent's owner, and workspace owners or admins")
		return false
	}
	return true
}

// resolveDeletionActor evaluates the actor and workspace role for already visible issues and projects.
func (h *Handler) resolveDeletionActor(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID, noun string, action capability.Capability) (actorType, actorID string, canDeleteAny, ok bool) {
	// Cloud PATs have no bound agent. Only task tokens identify machine creators.
	if isMachineCredentialActor(r) && r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, noun+" deletion requires a human or a bound agent identity")
		return "", "", false, false
	}
	wsID := uuidToString(workspaceID)
	actorType, actorID = h.resolveActor(r, requestUserID(r), wsID)
	if actorType != "member" {
		return actorType, actorID, false, true
	}
	member, ok := h.workspaceMember(w, r, wsID)
	return actorType, actorID, ok && capability.Can(member.Role, action, capability.Resource{Visible: true, Listed: true}), ok
}
