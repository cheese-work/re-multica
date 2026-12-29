package handler

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// An agent's tool_details_visibility: who can read the inputs and outputs of
// the tool calls in its run logs.
const (
	toolDetailsEveryone   = "everyone"
	toolDetailsRestricted = "restricted"
)

func validToolDetailsVisibility(v string) bool {
	return v == toolDetailsEveryone || v == toolDetailsRestricted
}

// toolDetailsAudience is who may read an agent's tool inputs and outputs.
type toolDetailsAudience struct {
	restricted bool
	// readers are the agent's owner and the workspace's owners and admins,
	// filled only when restricted.
	readers map[string]bool
}

// closedToolDetailsAudience is the answer when the audience cannot be read:
// restricted, with nobody allowed.
var closedToolDetailsAudience = toolDetailsAudience{restricted: true}

func (a toolDetailsAudience) allows(userID string) bool {
	return !a.restricted || (userID != "" && a.readers[userID])
}

// payloadFor returns the message as userID may read it.
func (a toolDetailsAudience) payloadFor(userID string, p protocol.TaskMessagePayload) protocol.TaskMessagePayload {
	if a.allows(userID) {
		return p
	}
	return p.WithoutToolDetails()
}

func (h *Handler) loadToolDetailsAudience(ctx context.Context, agentID pgtype.UUID) (toolDetailsAudience, error) {
	row, err := h.Queries.GetAgentToolDetailsReaders(ctx, agentID)
	if err != nil {
		return closedToolDetailsAudience, err
	}
	return newToolDetailsAudience(row.ToolDetailsVisibility, row.Readers), nil
}

// newToolDetailsAudience builds the audience from an agent's visibility and
// the readers its query listed.
func newToolDetailsAudience(visibility string, readerIDs []pgtype.UUID) toolDetailsAudience {
	if visibility != toolDetailsRestricted {
		return toolDetailsAudience{}
	}
	readers := make(map[string]bool, len(readerIDs))
	for _, id := range readerIDs {
		if id.Valid {
			readers[uuidToString(id)] = true
		}
	}
	return toolDetailsAudience{restricted: true, readers: readers}
}

func canGrantRestrictedToolDetailsRead(r *http.Request, actorType string) bool {
	member, ok := ctxMember(r.Context())
	return ok && actorType == "member" && middleware.IsLoginSession(r.Context()) &&
		capability.Can(member.Role, capability.AgentManageAny, capability.Resource{Visible: true, Listed: true})
}

// toolDetailsReader resolves the person allowed to read a restricted transcript.
func (h *Handler) toolDetailsReader(r *http.Request, task db.AgentTaskQueue, audience toolDetailsAudience) string {
	ctx := r.Context()
	workspaceID := middleware.WorkspaceIDFromContext(ctx)
	if principal, _ := middleware.PrincipalFromContext(ctx); principal.CredentialType == middleware.CredentialTaskToken {
		run, ok := middleware.TaskRunFromContext(ctx)
		if !ok {
			return ""
		}
		person := run.OriginatorID
		if !person.Valid {
			person = run.AccountableID
		}
		reader := uuidToString(person)
		if !audience.allows(reader) {
			return ""
		}
		agentID := parseUUIDOrInvalid(principal.AgentID)
		if !agentID.Valid || principal.TaskID == "" {
			return ""
		}
		agent, err := h.Queries.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{
			ID: agentID, WorkspaceID: parseUUID(workspaceID),
		})
		if err != nil || !agent.MayReadRestrictedToolDetails {
			return ""
		}
		slog.InfoContext(ctx, "agent read restricted tool details",
			"reader_agent_id", principal.AgentID, "reader_task_id", principal.TaskID,
			"source_task_id", uuidToString(task.ID))
		return reader
	}
	if isMachineCredentialActor(r) {
		return ""
	}
	userID := requestUserID(r)
	if actorType, _ := h.resolveActor(r, userID, workspaceID); actorType != "member" {
		return ""
	}
	return userID
}
