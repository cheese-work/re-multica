package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

const agentProfileOperation = "agent.profile.update.v1"

type agentProfileInput struct {
	Description          *string                     `json:"description"`
	ConversationStarters *[]AgentConversationStarter `json:"conversation_starters"`
}

type agentProfile struct {
	Description          string                     `json:"description"`
	ConversationStarters []AgentConversationStarter `json:"conversation_starters"`
}

type agentProfileChange struct {
	Before agentProfile `json:"before"`
	After  agentProfile `json:"after"`
}

func (in agentProfileInput) normalize() (agentProfile, error) {
	if in.Description == nil || in.ConversationStarters == nil {
		return agentProfile{}, errors.New("the profile operation requires description and conversation_starters")
	}
	if utf8.RuneCountInString(*in.Description) > maxAgentDescriptionLength {
		return agentProfile{}, fmt.Errorf("description must be %d characters or fewer", maxAgentDescriptionLength)
	}
	starters, err := normaliseAgentConversationStarters(*in.ConversationStarters)
	if err != nil {
		return agentProfile{}, err
	}
	return agentProfile{Description: *in.Description, ConversationStarters: starters}, nil
}

func readAgentProfile(target db.Agent) (agentProfile, error) {
	profile := agentProfile{Description: target.Description}
	if len(target.ConversationStarters) != 0 {
		if err := json.Unmarshal(target.ConversationStarters, &profile.ConversationStarters); err != nil {
			return agentProfile{}, err
		}
	}
	if profile.ConversationStarters == nil {
		profile.ConversationStarters = []AgentConversationStarter{}
	}
	return profile, nil
}

func (p agentProfile) includesCredential() bool {
	if configProposalHasCredential(p.Description) {
		return true
	}
	for _, starter := range p.ConversationStarters {
		if configProposalHasCredential(starter.Label) || configProposalHasCredential(starter.Prompt) {
			return true
		}
	}
	return false
}

func agentProfileRevision(target db.Agent, profile agentProfile) string {
	state, _ := json.Marshal([]any{target.ID, target.OwnerID, profile})
	return sha256Hex(string(state))
}

func checkAgentProfileApproval(w http.ResponseWriter, p db.AgentConfigProposal, target db.Agent, generation string, params *db.UpdateAgentParams) bool {
	current, err := readAgentProfile(target)
	var change agentProfileChange
	if err != nil || !configApprovalCurrent(p, agentProfileRevision(target, current), generation) ||
		json.Unmarshal(p.Changes, &change) != nil || agentProfileRevision(target, change.Before) != p.BeforeHash {
		writeError(w, http.StatusConflict, "agent profile proposal is no longer current")
		return false
	}
	after, err := (agentProfileInput{Description: &change.After.Description, ConversationStarters: &change.After.ConversationStarters}).normalize()
	if err != nil || after.includesCredential() {
		writeError(w, http.StatusConflict, "invalid saved agent profile proposal")
		return false
	}
	params.Description = pgtype.Text{String: after.Description, Valid: true}
	params.ConversationStarters, _ = json.Marshal(after.ConversationStarters)
	return true
}

// GetConfigApproval returns the state visible at the source. Only a workspace
// owner on a primary login session receives the stored preview and actions.
func (h *Handler) GetConfigApproval(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	const missing = "configuration proposal not found"
	member, ok := h.requireWorkspaceMember(w, r, workspaceIDFromURL(r, "id"), "workspace not found")
	if !ok {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "proposalId"), "proposal id")
	if !ok {
		return
	}
	p, err := h.Queries.GetConfigApproval(r.Context(), db.GetConfigApprovalParams{WorkspaceID: member.WorkspaceID, ID: id})
	if err != nil || (p.Operation.String != agentProfileOperation && p.Operation.String != workspaceRepoAddOperation) {
		writeError(w, http.StatusNotFound, missing)
		return
	}
	if _, ok := reviewConfigApprovalSource(w, r, h.Queries, h.DB, p, member, false, missing); !ok {
		return
	}
	generation := configApprovalGeneration()
	status := p.Status
	if status == "pending" && (!p.ExpiresAt.Valid || !p.ExpiresAt.Time.After(time.Now())) {
		status = "expired"
	}
	response := map[string]any{"id": uuidToString(p.ID), "status": status}
	if canPreviewConfigApproval(r, member) {
		revision, name := h.configApprovalPreviewRevision(r.Context(), p)
		canDecide := generation != "" && status == "pending" && configApprovalCurrent(p, revision, generation)
		if status == "pending" && p.BeforeHash != revision {
			response["status"] = "stale"
		}
		response["operation"] = p.Operation.String
		response["target_agent_id"] = uuidToString(p.TargetAgentID)
		response["target_name"] = name
		response["changes"] = json.RawMessage(p.Changes)
		response["can_decide"] = canDecide
	}
	writeJSON(w, http.StatusOK, response)
}

func configApprovalReference(id pgtype.UUID) string {
	return "[[config-approval:" + uuidToString(id) + "]]"
}

func (h *Handler) configApprovalPreviewRevision(ctx context.Context, p db.AgentConfigProposal) (revision, targetName string) {
	if p.Operation.String == workspaceRepoAddOperation {
		workspace, err := h.Queries.GetWorkspace(ctx, p.WorkspaceID)
		if err == nil {
			return sha256Hex(string(workspace.Repos)), ""
		}
		return "", ""
	}
	target, err := h.Queries.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: p.TargetAgentID, WorkspaceID: p.WorkspaceID})
	if err != nil {
		return "", ""
	}
	profile, err := readAgentProfile(target)
	if err != nil {
		return "", target.Name
	}
	return agentProfileRevision(target, profile), target.Name
}

func canPreviewConfigApproval(r *http.Request, member db.Member) bool {
	return middleware.IsPrimaryLoginSession(r.Context()) &&
		capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true})
}

func (p agentProfileInput) hasFields() bool {
	return p.Description != nil || p.ConversationStarters != nil
}

func deliverAgentProfileApproval(ctx context.Context, q *db.Queries, notices *inbox.Deferred, p db.AgentConfigProposal, task db.AgentTaskQueue) error {
	members, err := q.ListMembers(ctx, p.WorkspaceID)
	if err != nil {
		return err
	}
	projects, err := projectaccess.TaskProjects(ctx, q, task)
	if err != nil {
		return err
	}
	details, _ := json.Marshal(map[string]string{"proposal_id": uuidToString(p.ID)})
	for _, member := range members {
		if !capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
			continue
		}
		hidden, err := projectaccess.ForMember(ctx, q, member)
		if err != nil {
			return err
		}
		if !hidden.CanSeeProjects(projects) {
			continue
		}
		if _, _, err := inbox.Deliver(ctx, q, notices, inbox.Notification{Params: db.CreateInboxItemParams{
			WorkspaceID: p.WorkspaceID, RecipientType: string(publicapiv1.ActorMember), RecipientID: member.UserID,
			Type: inbox.TypeConfigApprovalRequested, Severity: "attention", Title: "Review an agent profile change",
			ActorType: pgtype.Text{String: "system", Valid: true}, Details: details,
		}}); err != nil {
			return err
		}
	}
	return nil
}
