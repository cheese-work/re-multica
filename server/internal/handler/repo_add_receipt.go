package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type repoAddContinuation struct {
	State    string `json:"state"`
	WakeupID string `json:"wakeup_id,omitempty"`
	TaskID   string `json:"task_id,omitempty"`
}

type repoAddReceipt struct {
	ID           string              `json:"id"`
	Status       string              `json:"status"`
	Repo         workspaceRepoRef    `json:"repo"`
	AppliedBy    string              `json:"applied_by"`
	AppliedAt    time.Time           `json:"applied_at"`
	Continuation repoAddContinuation `json:"continuation"`
}

// GetConfigApprovalReceipt recovers a committed approval after a lost response. It
// uses current source access and also works when new approvals are disabled.
func (h *Handler) GetConfigApprovalReceipt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	member, _, ok := h.configApprovalOwner(w, r)
	if !ok {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "proposalId"), "proposal id")
	if !ok {
		return
	}
	ctx := r.Context()
	proposal, err := h.Queries.GetConfigApproval(ctx, db.GetConfigApprovalParams{WorkspaceID: member.WorkspaceID, ID: id})
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "repository approval receipt not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read repository approval receipt")
		return
	}
	if proposal.Status != "applied" || !proposal.AppliedAt.Valid || !proposal.AppliedBy.Valid {
		writeError(w, http.StatusNotFound, "repository approval receipt not found")
		return
	}
	task, ok := reviewConfigApprovalSource(w, r, h.Queries, h.DB, proposal, member, false, "repository approval receipt not found")
	if !ok {
		return
	}
	if isAgentSettingsApproval(proposal.Operation.String) {
		writeAgentSettingsReceipt(w, proposal)
		return
	}
	var stored []workspaceRepoRef
	if json.Unmarshal(proposal.Changes, &stored) != nil || len(stored) != 1 {
		writeError(w, http.StatusInternalServerError, "failed to read the approved repository")
		return
	}
	continuation, err := readRepoAddContinuation(ctx, h.Queries, proposal, task)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read repository continuation")
		return
	}
	writeRepoAddReceipt(w, proposal, stored[0], continuation)
}

func writeRepoAddReceipt(w http.ResponseWriter, proposal db.AgentConfigProposal, repo workspaceRepoRef, next repoAddContinuation) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, repoAddReceipt{ID: uuidToString(proposal.ID), Status: proposal.Status, Repo: repo,
		AppliedBy: uuidToString(proposal.AppliedBy), AppliedAt: proposal.AppliedAt.Time, Continuation: next})
}

// queueRepoAddContinuation records one native one-shot wakeup using the receipt
// ID. The scheduler checks invocation, source policy and scope before a run.
func queueRepoAddContinuation(ctx context.Context, q *db.Queries, proposal db.AgentConfigProposal, task db.AgentTaskQueue, repo workspaceRepoRef) (repoAddContinuation, error) {
	var err error
	runAt := proposal.AppliedAt
	instruction := fmt.Sprintf("Repository %q was added to the workspace registry. Refresh the repository list and verify access before continuing the original task.", repo.URL)
	switch proposal.SourceKind {
	case "comment":
		issue, issueErr := q.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: task.IssueID, WorkspaceID: proposal.WorkspaceID})
		if issueErr != nil {
			return repoAddContinuation{}, issueErr
		}
		var active bool
		active, err = service.IssueAllowsWakeups(ctx, q, issue)
		if err != nil || !active {
			return repoAddContinuation{State: "unavailable"}, err
		}
		_, err = q.CreateIssueWakeup(ctx, db.CreateIssueWakeupParams{
			ID: proposal.ID, WorkspaceID: proposal.WorkspaceID, IssueID: task.IssueID,
			AgentID: task.AgentID, CreatedBy: task.OriginatorUserID, SourceTaskID: task.ID,
			ParentCommentID: proposal.SourceID, Instruction: instruction, Kind: "at", Mode: "once",
			Timezone: "UTC", NextFireAt: runAt, EventTypes: []string{},
		})
	case "chat_message":
		_, err = q.CreateChatWakeup(ctx, db.CreateChatWakeupParams{
			ID: proposal.ID, WorkspaceID: proposal.WorkspaceID, ChatSessionID: task.ChatSessionID,
			AgentID: task.AgentID, RequesterID: task.OriginatorUserID, SourceTaskID: task.ID,
			SourceMessageID: proposal.SourceID, Title: "Repository approved", Instruction: instruction, Kind: "at",
			FireAt: runAt, NextEvalAt: runAt, ExpiresAt: pgtype.Timestamptz{Time: runAt.Time.Add(24 * time.Hour), Valid: true},
		})
	default:
		return repoAddContinuation{}, fmt.Errorf("unsupported repository proposal source %q", proposal.SourceKind)
	}
	if err != nil {
		return repoAddContinuation{}, err
	}
	return repoAddContinuation{State: "scheduled", WakeupID: uuidToString(proposal.ID)}, nil
}

func readRepoAddContinuation(ctx context.Context, q *db.Queries, proposal db.AgentConfigProposal, task db.AgentTaskQueue) (repoAddContinuation, error) {
	var runID pgtype.UUID
	var waiting bool
	switch proposal.SourceKind {
	case "comment":
		w, err := q.GetIssueWakeup(ctx, db.GetIssueWakeupParams{WorkspaceID: proposal.WorkspaceID, ID: proposal.ID})
		if err != nil && !isNotFound(err) {
			return repoAddContinuation{}, err
		}
		if w.SourceTaskID == task.ID && w.IssueID == task.IssueID {
			runID, waiting = w.LastTaskID, w.Enabled && !w.DisabledAt.Valid
		}
	case "chat_message":
		w, err := q.GetChatWakeupInSession(ctx, db.GetChatWakeupInSessionParams{ID: proposal.ID, ChatSessionID: task.ChatSessionID})
		if err != nil && !isNotFound(err) {
			return repoAddContinuation{}, err
		}
		if w.SourceTaskID == task.ID && w.WorkspaceID == proposal.WorkspaceID {
			runID, waiting = w.LastTaskID, w.Status == "active"
		}
	}
	switch {
	case runID.Valid:
		return repoAddContinuation{State: "started", WakeupID: uuidToString(proposal.ID), TaskID: uuidToString(runID)}, nil
	case waiting:
		return repoAddContinuation{State: "scheduled", WakeupID: uuidToString(proposal.ID)}, nil
	default:
		return repoAddContinuation{State: "unavailable"}, nil
	}
}
