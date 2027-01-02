package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// ApplyConfigApproval verifies the bound passkey assertion and applies the
// saved change. The change, approval receipt and proof commit together.
func (h *Handler) ApplyConfigApproval(w http.ResponseWriter, r *http.Request) {
	member, sessionID, generation, ok := h.authorizeConfigApproval(w, r)
	if !ok {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "proposalId"), "proposal id")
	if !ok {
		return
	}
	var proof struct {
		SecondFactorRequest
		ProviderBrakeConfirmations []string `json:"provider_brake_confirmations"`
	}
	raw, proofErr := decodeConfigProposalObject(r.Body, "ceremony", "credential", "provider_brake_confirmations")
	validProof := proofErr == nil && json.Unmarshal(raw, &proof) == nil && proof.Ceremony != "" && len(proof.Credential) != 0
	ctx := r.Context()
	locator, err := h.Queries.GetConfigApproval(ctx, db.GetConfigApprovalParams{ID: id, WorkspaceID: member.WorkspaceID})
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "configuration proposal not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read configuration proposal")
		return
	}
	if locator.Operation.String == workspaceSettingsOperation && !providerBrakeOnly(locator.Changes) {
		writeError(w, http.StatusConflict, workspaceSettingsWaiting)
		return
	}
	var catalog *agentApprovalCatalog
	if isAgentModelApproval(locator.Operation.String) {
		catalog = h.readAgentApprovalCatalog(ctx, locator)
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to apply configuration proposal")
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
	// Task enqueue and runtime switches take the agent before its workspace.
	var target db.Agent
	if isAgentSettingsApproval(locator.Operation.String) {
		target, err = q.GetAgentForUpdate(ctx, locator.TargetAgentID)
		if isNotFound(err) {
			writeError(w, http.StatusNotFound, "configuration proposal not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to lock agent settings")
			return
		}
	}
	if locator.Operation.String == workspaceSettingsOperation {
		// Hold the same policy fence as the eventual write while taking
		// the snapshot, so a fallback sweep cannot change bindings in between.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::uuid::text || ':provider_limits', 0))`, member.WorkspaceID); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to lock provider policy")
			return
		}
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
	proposal, err := q.GetConfigApproval(ctx, db.GetConfigApprovalParams{ID: id, WorkspaceID: member.WorkspaceID})
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "configuration proposal not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read configuration proposal")
		return
	}
	if err := lockConfigApprovalSource(ctx, tx, proposal); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to check proposal source")
		return
	}
	task, ok := reviewConfigApprovalSource(w, r, q, tx, proposal, member, true, "configuration proposal not found")
	if !ok {
		return
	}
	var settings approvedAgentSettings
	var stored []workspaceRepoRef
	projectID := projectRepoApprovalTarget(proposal)
	var project db.Project
	var workspaceSettings db.UpdateWorkspaceParams
	var pause db.SetAgentRuntimesPausedParams
	var pauseCount int
	if proposal.Operation.String == machinePauseOperation {
		pause, pauseCount, ok = checkMachinePauseApproval(w, ctx, q, tx, proposal, task, generation, true)
		if !ok {
			return
		}
	} else if proposal.Operation.String == agentRuntimeOrderOperation {
		settings, ok = h.checkRuntimeOrderApproval(w, r, q, tx, proposal, target, task, member, generation)
		if !ok {
			return
		}
	} else if isAgentSettingsApproval(proposal.Operation.String) {
		if isAgentModelApproval(proposal.Operation.String) {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM agent_runtime WHERE id = $1 AND workspace_id = $2 FOR SHARE NOWAIT`, target.RuntimeID, member.WorkspaceID); err != nil {
				writeError(w, http.StatusConflict, "the agent runtime changed; try again")
				return
			}
		}
		settings, ok = h.validateAgentSettingsApproval(w, r, q, proposal, target, task, generation, catalog, nil)
		if !ok {
			return
		}
	} else if proposal.Operation.String == workspaceSettingsOperation {
		workspaceSettings, ok = h.checkWorkspaceConfigApproval(w, r, q, tx, proposal, workspace, generation)
		if !ok {
			return
		}
		var change workspaceConfigChange
		if json.Unmarshal(proposal.Changes, &change) != nil {
			writeError(w, http.StatusConflict, "workspace settings proposal is no longer valid")
			return
		}
		plan, err := h.planProviderBrake(ctx, q, member, change.After.Limits)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to check provider routes")
			return
		}
		if !confirmProviderBrake(w, plan.Impacts, proof.ProviderBrakeConfirmations) {
			return
		}
		if len(plan.HoldAgents) > 0 {
			workspaceSettings.Settings, err = recordProviderBrakeHolds(workspaceSettings.Settings, plan.HoldAgents)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to record provider brake confirmations")
				return
			}
		}
	} else {
		if !configApprovalCurrent(proposal, sha256Hex(string(workspace.Repos)), generation) {
			writeError(w, http.StatusConflict, "repository proposal is no longer current")
			return
		}
		var existing []workspaceRepoRef
		if json.Unmarshal(proposal.Changes, &stored) != nil || len(stored) != 1 || !validProposalRepoURL(stored[0].URL) ||
			json.Unmarshal(workspace.Repos, &existing) != nil || existing == nil {
			writeError(w, http.StatusConflict, "invalid saved repository proposal")
			return
		}
		registered := slices.ContainsFunc(existing, func(repo workspaceRepoRef) bool { return repo.URL == stored[0].URL })
		if projectID.Valid {
			if !registered || lockProjectRepoApprovalTarget(ctx, tx, workspace.ID, projectID) != nil {
				writeError(w, http.StatusConflict, errProjectRepoApprovalStale.Error())
				return
			}
			project, err = checkProjectRepoApproval(ctx, q, workspace.ID, projectID, stored[0].URL)
			if err != nil {
				writeError(w, http.StatusConflict, errProjectRepoApprovalStale.Error())
				return
			}
		} else if registered {
			writeError(w, http.StatusConflict, "this repository is already registered")
			return
		}
	}
	if !validProof {
		writeError(w, http.StatusBadRequest, "a passkey assertion is required")
		return
	}
	if !h.requirePasskeysAvailable(w) {
		return
	}
	accepted, err := h.acceptPasskeyWith(ctx, q, member.UserID, configApprovalScope(proposal, sessionID, period), proof.SecondFactorRequest)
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
	if proposal.Operation.String == agentModelArgsResendOperation {
		awaiting, err := q.RecordConfigAwaitingCaller(ctx, db.RecordConfigAwaitingCallerParams{
			ID: proposal.ID, ApprovedBy: member.UserID, ApprovalPeriodID: period.id,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusConflict, "agent settings proposal expired")
			return
		}
		if err != nil || tx.Commit(ctx) != nil {
			writeError(w, http.StatusInternalServerError, "failed to record the approval")
			return
		}
		writeAgentSecretAwaitingReceipt(w, awaiting, task, http.StatusAccepted)
		return
	}
	if isAgentSettingsApproval(proposal.Operation.String) {
		h.applyApprovedAgentSettings(w, r, tx, q, proposal, member, target, settings, task)
		return
	}
	var updated db.Workspace
	var resource db.ProjectResource
	title, instruction := "Workspace settings approved", "Verify the workspace context and settings before continuing the original task."
	var pausedRuntimes []db.AgentRuntime
	if proposal.Operation.String == machinePauseOperation {
		rows, err := writeRuntimePause(ctx, q, pause)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to update machine pause state")
			return
		}
		if len(rows) != pauseCount || slices.ContainsFunc(rows, func(rt db.AgentRuntime) bool {
			return rt.PausedAt.Valid != pause.Paused || rt.PauseReason != pause.PauseReason
		}) {
			writeError(w, http.StatusConflict, "the machine changed during approval; file a new request")
			return
		}
		pausedRuntimes = rows
		title, instruction = "Machine resumed", "The machine resumed taking work. Continue the original task."
		if pause.Paused {
			title, instruction = "Machine paused", "The machine was paused with the stored reason. Check active runs before continuing the original task."
		}
	} else if proposal.Operation.String == workspaceSettingsOperation {
		result, err := q.ApplyApprovedWorkspaceSettings(ctx, db.ApplyApprovedWorkspaceSettingsParams{
			ID: workspace.ID, Context: workspaceSettings.Context, Settings: workspaceSettings.Settings,
		})
		if err != nil || !result.Verified {
			writeError(w, http.StatusInternalServerError, "failed to verify the workspace settings")
			return
		}
		updated = result.Workspace
	} else if projectID.Valid {
		resource, err = appendApprovedProjectRepo(ctx, q, project, member, stored[0])
		if err != nil {
			writeError(w, http.StatusConflict, "could not attach the repository to the project")
			return
		}
		title = "Project repository approved"
		instruction = fmt.Sprintf("Repository %q was attached to the issue's project. Verify checkout before continuing the original task.", stored[0].URL)
	} else {
		result, err := q.AppendApprovedWorkspaceRepo(ctx, db.AppendApprovedWorkspaceRepoParams{
			ID: workspace.ID, BeforeRepos: workspace.Repos, Change: proposal.Changes,
		})
		if err != nil || !result.Verified {
			writeError(w, http.StatusInternalServerError, "failed to verify the repository append")
			return
		}
		updated = result.Workspace
		title, instruction = "Repository approved", repoAddInstruction(stored[0])
	}
	receipt, err := q.RecordConfigApproval(ctx, db.RecordConfigApprovalParams{ID: id, AppliedBy: member.UserID, Operation: proposal.Operation})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusConflict, "repository proposal is no longer current")
		return
	}
	var next configContinuation
	if err == nil {
		next, err = queueConfigContinuation(ctx, q, receipt, task, title, instruction)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "issue_wakeup_active_limit" {
		writeErrorCode(w, http.StatusConflict, "wakeup_capacity_exceeded", pgErr.Message+". Disable an existing wakeup and approve again.")
		return
	}
	if err != nil || tx.Commit(ctx) != nil {
		writeError(w, http.StatusInternalServerError, "failed to apply configuration proposal")
		return
	}
	if proposal.Operation.String == machinePauseOperation {
		h.notifyRuntimeResume(pause.Paused, pausedRuntimes)
		h.publish(protocol.EventDaemonRegister, uuidToString(proposal.WorkspaceID), string(publicapiv1.ActorMember), uuidToString(member.UserID), map[string]any{"action": "update"})
		writeAgentSettingsReceipt(w, receipt, &next)
		return
	}
	if projectID.Valid {
		h.publish(protocol.EventProjectResourceCreated, uuidToString(workspace.ID), string(publicapiv1.ActorMember), uuidToString(member.UserID),
			map[string]any{"resource": projectResourceToResponse(resource), "project_id": uuidToString(projectID)})
	} else {
		h.publish(protocol.EventWorkspaceUpdated, uuidToString(workspace.ID), string(publicapiv1.ActorMember), uuidToString(member.UserID),
			map[string]any{"workspace": h.workspaceToResponse(updated)})
	}
	if proposal.Operation.String == workspaceSettingsOperation {
		writeAgentSettingsReceipt(w, receipt, &next)
	} else {
		writeRepoAddReceipt(w, receipt, stored[0], next)
	}
}

func lockConfigApprovalSource(ctx context.Context, tx pgx.Tx, proposal db.AgentConfigProposal) error {
	if proposal.SourceKind == "issue" {
		_, err := tx.Exec(ctx, `SELECT 1 FROM issue WHERE id = $1 AND workspace_id = $2 FOR SHARE`, proposal.SourceID, proposal.WorkspaceID)
		return err
	}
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
