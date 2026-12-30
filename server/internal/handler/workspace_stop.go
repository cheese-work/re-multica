package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

func (h *Handler) GetWorkspaceStop(w http.ResponseWriter, r *http.Request) {
	member, ok := h.requireWorkspaceMember(w, r, workspaceIDFromURL(r, "id"), "workspace not found")
	if !ok {
		return
	}
	state, err := h.Queries.GetWorkspaceStop(r.Context(), member.WorkspaceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load Stop")
		return
	}
	type endingRun struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Agent string `json:"agent"`
	}
	runs := []endingRun{}
	if state.Stopped && middleware.IsPrimaryLoginSession(r.Context()) && canChangeWorkspaceStop(member) {
		ctx, wsID := r.Context(), uuidToString(member.WorkspaceID)
		hidden, err := h.hiddenProjects(r, wsID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to check run access")
			return
		}
		rows, err := h.Queries.ListWorkspaceStopRuns(ctx, db.ListWorkspaceStopRunsParams{Workspace: member.WorkspaceID, Viewer: member.UserID})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list ending runs")
			return
		}
		tasks := make([]db.AgentTaskQueue, len(rows))
		for i, row := range rows {
			tasks[i] = row.AgentTaskQueue
		}
		projects, err := projectaccess.TasksProjects(ctx, h.Queries, tasks)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to check run access")
			return
		}
		for i, row := range rows {
			if !slices.Contains(projects[i], projectaccess.Unresolved) && hidden.CanSeeProjects(projects[i]) && h.canAccessPrivateAgent(ctx, row.Agent, string(publicapiv1.ActorMember), uuidToString(member.UserID), wsID) {
				runs = append(runs, endingRun{ID: uuidToString(row.AgentTaskQueue.ID), Title: row.Title, Agent: row.Agent.Name})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"stopped": state.Stopped, "revision": state.StopRevision, "runs": runs})
}

// ConfirmWorkspaceStop starts a passkey confirmation or applies its answer.
func (h *Handler) ConfirmWorkspaceStop(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	member, ok := h.requireWorkspaceMember(w, r, workspaceIDFromURL(r, "id"), "workspace not found")
	if !ok {
		return
	}
	token, _ := sessionTokenFromRequest(r)
	sessionID := auth.SessionIDFromToken(token)
	if !middleware.IsPrimaryLoginSession(ctx) || sessionID == "" || !canChangeWorkspaceStop(member) {
		writeError(w, http.StatusForbidden, "a signed-in workspace owner or admin must confirm Stop")
		return
	}
	var req struct {
		Stopped  *bool                `json:"stopped"`
		Revision *int64               `json:"revision"`
		Proof    *SecondFactorRequest `json:"proof"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Stopped == nil || req.Revision == nil ||
		(req.Proof != nil && (req.Proof.Method != twoFactorMethodPasskey || !req.Proof.complete())) {
		writeError(w, http.StatusBadRequest, "invalid Stop confirmation")
		return
	}
	if !h.requirePasskeysAvailable(w) {
		return
	}
	state, err := h.Queries.GetWorkspaceStop(ctx, member.WorkspaceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load Stop")
		return
	}
	if state.StopRevision != *req.Revision || state.Stopped == *req.Stopped {
		writeError(w, http.StatusConflict, "Stop changed; refresh and try again")
		return
	}
	period, err := readTwoFactorPeriod(ctx, h.Queries, member.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read passkey setup")
		return
	}
	scope := passkeyCeremonyScope{
		purpose: passkeyCeremonyConfigApproval,
		confirmationBinding: sha256Hex(fmt.Sprintf("workspace-stop:%s:%d:%t:%s:%s",
			uuidToString(member.WorkspaceID), *req.Revision, *req.Stopped, sessionID, uuidToString(period.id))),
	}
	if req.Proof == nil {
		if user, ok := h.loadLiveUser(w, r, uuidToString(member.UserID)); ok {
			h.beginPasskeyAssertion(w, r, user, scope)
		}
		return
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save Stop")
		return
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	if err := lockTwoFactorPeriod(ctx, q, member.UserID, period); err != nil {
		writeError(w, http.StatusConflict, "passkey setup could not be confirmed")
		return
	}
	// Take workspace before membership, as repository approvals do.
	if _, err := q.LockWorkspaceForRepoApproval(ctx, member.WorkspaceID); err != nil {
		writeError(w, http.StatusConflict, "workspace is no longer available")
		return
	}
	member, err = q.GetMemberForUpdate(ctx, member.ID)
	if err != nil || !canChangeWorkspaceStop(member) {
		writeError(w, http.StatusForbidden, "only a workspace owner or admin can change Stop")
		return
	}
	accepted, err := h.acceptPasskeyWith(ctx, q, member.UserID, scope, *req.Proof)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to verify passkey")
		return
	}
	if !accepted {
		if err := tx.Commit(ctx); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to finish passkey verification")
			return
		}
		writeError(w, http.StatusForbidden, "passkey assertion was rejected")
		return
	}
	revision, err := q.SetWorkspaceStop(ctx, db.SetWorkspaceStopParams{
		ID: member.WorkspaceID, Stopped: *req.Stopped, StopRevision: *req.Revision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusConflict, "Stop changed; refresh and try again")
		return
	}
	if err != nil || tx.Commit(ctx) != nil {
		writeError(w, http.StatusInternalServerError, "failed to save Stop")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stopped": *req.Stopped, "revision": revision})
}

func canChangeWorkspaceStop(member db.Member) bool {
	return capability.Can(member.Role, capability.WorkspaceUpdate, capability.Resource{Visible: true, Listed: true})
}
