package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

// ApplyRepoAddApproval appends the stored repository after verifying the bound
// passkey assertion. The registry, approval receipt and proof commit together.
func (h *Handler) ApplyRepoAddApproval(w http.ResponseWriter, r *http.Request) {
	member, sessionID, generation, ok := h.authorizeRepoApproval(w, r)
	if !ok {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "proposalId"), "proposal id")
	if !ok {
		return
	}
	var proof SecondFactorRequest
	raw, proofErr := decodeConfigProposalObject(r.Body, "ceremony", "credential")
	validProof := proofErr == nil && json.Unmarshal(raw, &proof) == nil && proof.Ceremony != "" && len(proof.Credential) != 0
	ctx := r.Context()
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to apply repository proposal")
		return
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	period, err := readTwoFactorPeriod(ctx, q, member.UserID)
	if err == nil {
		err = lockTwoFactorPeriod(ctx, q, member.UserID, period)
	}
	if errors.Is(err, errTwoFactorSetupChanged) {
		writeError(w, http.StatusForbidden, "passkey setup changed")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to check passkey setup")
		return
	}
	workspace, err := q.LockWorkspaceForRepoApproval(ctx, member.WorkspaceID)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read repository registry")
		return
	}
	member, err = q.GetMemberForUpdate(ctx, member.ID)
	if err != nil && !isNotFound(err) {
		writeError(w, http.StatusInternalServerError, "failed to check workspace membership")
		return
	}
	if err != nil || !capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
		writeError(w, http.StatusForbidden, "only a workspace owner can approve this change")
		return
	}
	proposal, err := q.GetRepoAddApproval(ctx, db.GetRepoAddApprovalParams{ID: id, WorkspaceID: member.WorkspaceID})
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "repository proposal not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read repository proposal")
		return
	}
	if err := lockRepoAddSource(ctx, tx, proposal); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to check proposal source")
		return
	}
	task, ok := reviewRepoAddSource(w, r, q, tx, proposal, member, true, "repository proposal not found")
	if !ok {
		return
	}
	if !repoApprovalCurrent(proposal, workspace, generation) {
		writeError(w, http.StatusConflict, "repository proposal is no longer current")
		return
	}
	var stored, existing []workspaceRepoRef
	if json.Unmarshal(proposal.Changes, &stored) != nil || len(stored) != 1 || !validProposalRepoURL(stored[0].URL) ||
		json.Unmarshal(workspace.Repos, &existing) != nil || existing == nil {
		writeError(w, http.StatusConflict, "invalid saved repository proposal")
		return
	}
	if slices.ContainsFunc(existing, func(repo workspaceRepoRef) bool { return repo.URL == stored[0].URL }) {
		writeError(w, http.StatusConflict, "this repository is already registered")
		return
	}
	if !validProof {
		writeError(w, http.StatusBadRequest, "a passkey assertion is required")
		return
	}
	if !h.requirePasskeysAvailable(w) {
		return
	}
	accepted, err := h.acceptPasskeyWith(ctx, q, member.UserID, repoApprovalScope(proposal, sessionID, period), proof)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to verify passkey assertion")
		return
	}
	if !accepted {
		if err := tx.Commit(ctx); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to finish the passkey check")
			return
		}
		writeError(w, http.StatusForbidden, "passkey assertion was rejected")
		return
	}
	updated, err := q.AppendApprovedWorkspaceRepo(ctx, db.AppendApprovedWorkspaceRepoParams{
		ID: workspace.ID, BeforeRepos: workspace.Repos, Change: proposal.Changes,
	})
	if err != nil || !updated.Verified {
		writeError(w, http.StatusInternalServerError, "failed to verify the repository append")
		return
	}
	receipt, err := q.RecordRepoAddApproval(ctx, db.RecordRepoAddApprovalParams{ID: id, AppliedBy: member.UserID})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusConflict, "repository proposal is no longer current")
		return
	}
	var next repoAddContinuation
	if err == nil {
		next, err = queueRepoAddContinuation(ctx, q, receipt, task, stored[0])
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "issue_wakeup_active_limit" {
		writeErrorCode(w, http.StatusConflict, "wakeup_capacity_exceeded", pgErr.Message+". Disable an existing wakeup and approve again.")
		return
	}
	if err != nil || tx.Commit(ctx) != nil {
		writeError(w, http.StatusInternalServerError, "failed to apply repository proposal")
		return
	}
	h.publish(protocol.EventWorkspaceUpdated, uuidToString(workspace.ID), string(publicapiv1.ActorMember), uuidToString(member.UserID),
		map[string]any{"workspace": h.workspaceToResponse(updated.Workspace)})
	writeRepoAddReceipt(w, receipt, stored[0], next)
}

func lockRepoAddSource(ctx context.Context, tx pgx.Tx, proposal db.AgentConfigProposal) error {
	// Use the source-before-task lock order shared by proposal creation and deletion.
	for _, lock := range []struct {
		sql string
		id  pgtype.UUID
	}{
		{`SELECT 1 FROM issue i JOIN comment c ON c.issue_id = i.id WHERE c.id = $1 FOR SHARE OF i, c`, proposal.SourceID},
		{`SELECT 1 FROM chat_session WHERE id = (SELECT chat_session_id FROM agent_task_queue WHERE id = $1) FOR KEY SHARE`, proposal.TaskID},
		{`SELECT 1 FROM agent_task_queue WHERE id = $1 FOR SHARE`, proposal.TaskID},
		{`SELECT 1 FROM chat_message WHERE id = $1 FOR SHARE`, proposal.SourceID},
	} {
		if _, err := tx.Exec(ctx, lock.sql, lock.id); err != nil {
			return err
		}
	}
	return nil
}
