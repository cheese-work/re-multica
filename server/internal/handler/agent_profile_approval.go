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
	"github.com/jackc/pgx/v5"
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
	if err != nil || (p.Operation.String != agentProfileOperation && p.Operation.String != workspaceRepoAddOperation &&
		p.Operation.String != machinePauseOperation && p.Operation.String != workspaceSettingsOperation) {
		writeError(w, http.StatusNotFound, missing)
		return
	}
	providerOnly := p.Operation.String == workspaceSettingsOperation && providerBrakeOnly(p.Changes)
	task, ok := reviewConfigApprovalSource(w, r, h.Queries, h.DB, p, member, false, missing)
	if !ok {
		return
	}
	ownerPreview := canPreviewConfigApproval(r, member)
	generation := configApprovalGeneration()
	status, targetName, err := configApprovalState(r.Context(), h.Queries, p, ownerPreview, generation)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read configuration approval status")
		return
	}
	response := map[string]any{"id": uuidToString(p.ID), "status": status}
	if ownerPreview {
		var changes any = json.RawMessage(p.Changes)
		if p.Operation.String == agentProfileOperation || projectRepoApprovalTarget(p).Valid {
			response["target_name"] = targetName
		}
		if p.Operation.String == machinePauseOperation && status == "pending" {
			preview, err := h.currentMachinePausePreview(r.Context(), p, task)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to read the machine's active runs")
				return
			}
			if preview == nil {
				status = "stale"
				response["status"] = status
			} else {
				changes = preview
			}
		}
		if providerOnly && p.Status == "pending" && status != "expired" {
			var change workspaceConfigChange
			if json.Unmarshal(p.Changes, &change) != nil {
				writeError(w, http.StatusConflict, "workspace settings proposal is no longer valid")
				return
			}
			plan, err := h.planProviderBrake(r.Context(), h.Queries, member, change.After.Limits)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to check provider routes")
				return
			}
			response["provider_brake_impacts"] = plan.Impacts
		}
		response["expires_at"] = p.ExpiresAt.Time
		if p.AppliedAt.Valid {
			response["applied_at"] = p.AppliedAt.Time
		}
		response["operation"] = p.Operation.String
		response["target_agent_id"] = uuidToString(p.TargetAgentID)
		response["changes"] = changes
		if p.Operation.String == machinePauseOperation || p.Operation.String == workspaceSettingsOperation {
			response["reason"] = p.Reason
		}
		current := status == "pending"
		response["can_decide"] = current && (p.Operation.String != workspaceSettingsOperation || providerOnly)
		if p.Operation.String == workspaceSettingsOperation {
			response["can_decline"] = current
			if !providerOnly {
				response["waiting_for_review"] = current
			}
			if p.SourceKind == "issue" && generation != "" {
				another, err := h.hasOtherPendingIssueContext(r.Context(), p, generation)
				if err != nil {
					writeError(w, http.StatusInternalServerError, "failed to check for other context proposals")
					return
				}
				response["another_pending"] = another
			}
		}
	} else if status == "pending" && configApprovalSupportsWaiting(p) && middleware.IsPrimaryLoginSession(r.Context()) {
		waiting, err := h.approvalWaiting(r.Context(), p, task)
		if err != nil && !isNotFound(err) {
			writeError(w, http.StatusInternalServerError, "failed to read approval waiting state")
			return
		}
		if waiting != nil {
			response["waiting"] = waiting
		}
	}
	writeJSON(w, http.StatusOK, response)
}

func configApprovalState(ctx context.Context, q *db.Queries, p db.AgentConfigProposal, includeTargetName bool, generation string) (status, targetName string, err error) {
	status = p.Status
	if status == "pending" && (!p.ExpiresAt.Valid || !p.ExpiresAt.Time.After(time.Now())) {
		status = "expired"
	}
	if status == "pending" && (generation == "" || p.ApprovalGeneration.String != generation) {
		status = "stale"
	}
	if p.Operation.String == agentProfileOperation && (status == "pending" || includeTargetName) {
		target, err := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: p.TargetAgentID, WorkspaceID: p.WorkspaceID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", "", err
		}
		profile, profileErr := readAgentProfile(target)
		if status == "pending" && (err != nil || profileErr != nil || agentProfileRevision(target, profile) != p.BeforeHash) {
			status = "stale"
		}
		return status, target.Name, nil
	}
	if target := projectRepoApprovalTarget(p); target.Valid && (status == "pending" || includeTargetName) {
		var changes []workspaceRepoRef
		if json.Unmarshal(p.Changes, &changes) != nil || len(changes) != 1 {
			return "stale", "", nil
		}
		project, err := checkProjectRepoApproval(ctx, q, p.WorkspaceID, target, changes[0].URL)
		if status == "pending" && err != nil {
			status = "stale"
		}
		targetName = project.Title
	}
	if status == "pending" && p.Operation.String != machinePauseOperation {
		workspace, err := q.GetWorkspace(ctx, p.WorkspaceID)
		if err != nil {
			return "", "", err
		}
		revision := sha256Hex(string(workspace.Repos))
		if p.Operation.String == workspaceSettingsOperation {
			revision = workspaceConfigRevision(workspace)
		}
		if revision != p.BeforeHash {
			status = "stale"
		}
	}
	return status, targetName, nil
}

func canPreviewConfigApproval(r *http.Request, member db.Member) bool {
	return middleware.IsPrimaryLoginSession(r.Context()) &&
		capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true})
}

func (p agentProfileInput) hasFields() bool {
	return p.Description != nil || p.ConversationStarters != nil
}

func deliverConfigApproval(ctx context.Context, q *db.Queries, notices *inbox.Deferred, p db.AgentConfigProposal, task db.AgentTaskQueue) error {
	members, err := q.ListMembers(ctx, p.WorkspaceID)
	if err != nil {
		return err
	}
	projects, err := projectaccess.TaskProjects(ctx, q, task)
	if err != nil {
		return err
	}
	links := map[string]string{"proposal_id": uuidToString(p.ID)}
	var issueID pgtype.UUID
	if p.SourceKind == "comment" {
		issueID = task.IssueID
		links["comment_id"] = uuidToString(p.SourceID)
	}
	details, _ := json.Marshal(links)
	var title string
	switch p.Operation.String {
	case machinePauseOperation:
		title = "Review a machine pause or resume request"
	case workspaceRepoAddOperation:
		title = "Review a repository addition"
	case workspaceSettingsOperation:
		title = "Review provider limits"
	default:
		title = "Review an agent profile change"
	}
	chatOriginatorOnly := p.Operation.String == workspaceRepoAddOperation ||
		p.Operation.String == workspaceSettingsOperation || p.Operation.String == machinePauseOperation
	for _, member := range members {
		if chatOriginatorOnly && p.SourceKind == "chat_message" && member.UserID != task.OriginatorUserID {
			continue
		}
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
			IssueID: issueID, Type: inbox.TypeConfigApprovalRequested, Severity: "attention", Title: title,
			ActorType: pgtype.Text{String: "system", Valid: true}, Details: details,
		}}); err != nil {
			return err
		}
	}
	return nil
}
