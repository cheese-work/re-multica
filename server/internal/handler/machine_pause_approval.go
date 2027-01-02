package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const machinePauseOperation = "machine.pause.update.v1"

type machinePauseInput struct {
	RuntimeID   pgtype.UUID `json:"runtime_id"`
	Paused      *bool       `json:"paused"`
	PauseReason *string     `json:"pause_reason,omitempty"`
}

type machinePauseChange struct {
	machinePauseInput
	MachineName string `json:"machine_name"`
	DaemonID    string `json:"daemon_id"`
	ActiveRuns  int64  `json:"active_runs"`
}

func (h *Handler) CreateMachinePauseProposal(w http.ResponseWriter, r *http.Request) {
	h.createWorkspaceConfigProposal(w, r, machinePauseOperation)
}

func decodeMachinePauseProposal(r *http.Request) (machinePauseInput, string, string, error) {
	var input struct {
		machinePauseInput
		Reason     string `json:"reason"`
		RequestKey string `json:"request_key"`
	}
	raw, err := decodeConfigProposalObject(r.Body, "runtime_id", "paused", "pause_reason", "reason", "request_key")
	if err != nil || json.Unmarshal(raw, &input) != nil || !input.valid() {
		return machinePauseInput{}, "", "", errors.New("provide a runtime ID and paused; a pause requires its exact reason (up to 200 characters)")
	}
	if strings.TrimSpace(input.Reason) == "" || utf8.RuneCountInString(input.Reason) > 500 || len(input.RequestKey) > 128 ||
		strings.ContainsRune(input.Reason, 0) || strings.ContainsRune(input.RequestKey, 0) ||
		configProposalHasCredential(input.Reason) || configProposalHasCredential(input.RequestKey) {
		return machinePauseInput{}, "", "", errors.New("provide a reason up to 500 characters and a request key up to 128 bytes without credentials")
	}
	return input.machinePauseInput, input.Reason, input.RequestKey, nil
}

func (in machinePauseInput) valid() bool {
	if !in.RuntimeID.Valid || in.Paused == nil {
		return false
	}
	if !*in.Paused {
		return in.PauseReason == nil
	}
	return in.PauseReason != nil && strings.TrimSpace(*in.PauseReason) != "" &&
		utf8.RuneCountInString(*in.PauseReason) <= maxRuntimePauseReasonLen &&
		!strings.ContainsRune(*in.PauseReason, 0) && !configProposalHasCredential(*in.PauseReason)
}

func machinePauseTarget(ctx context.Context, q *db.Queries, workspace, originator, runtime pgtype.UUID) (db.AgentRuntime, error) {
	rt, err := q.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{ID: runtime, WorkspaceID: workspace})
	if err != nil || !rt.DaemonID.Valid || rt.DaemonID.String == "" {
		return db.AgentRuntime{}, errors.New("machine not found")
	}
	member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{WorkspaceID: workspace, UserID: originator})
	if err != nil || !(rt.OwnerID.Valid && rt.OwnerID == originator ||
		capability.Can(member.Role, capability.RuntimeManageAny, capability.Resource{Visible: true, Listed: true})) {
		return db.AgentRuntime{}, errors.New("machine not found")
	}
	return rt, nil
}

// Lock the same workspace-scoped rows as the direct pause path. NOWAIT
// avoids adding a wait on a runtime while approval holds its source locks.
func machinePauseRevision(ctx context.Context, conn dbExecutor, rt db.AgentRuntime, lock bool) ([]pgtype.UUID, string, error) {
	query := `SELECT id, paused_at, pause_reason, resumed_at FROM agent_runtime
		WHERE workspace_id = $1 AND daemon_id = $2 ORDER BY id`
	if lock {
		query += " FOR NO KEY UPDATE NOWAIT"
	}
	rows, err := conn.Query(ctx, query, rt.WorkspaceID, rt.DaemonID)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var ids []pgtype.UUID
	state := []any{rt.DaemonID}
	found := false
	for rows.Next() {
		var id pgtype.UUID
		var paused, resumed pgtype.Timestamptz
		var reason pgtype.Text
		if err := rows.Scan(&id, &paused, &reason, &resumed); err != nil {
			return nil, "", err
		}
		found = found || id == rt.ID
		ids = append(ids, id)
		state = append(state, id, paused, reason, resumed)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if !found {
		return nil, "", errors.New("machine target changed")
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, "", err
	}
	return ids, sha256Hex(string(raw)), nil
}

func (h *Handler) prepareMachinePause(ctx context.Context, workspace pgtype.UUID, task db.AgentTaskQueue, input machinePauseInput) (machinePauseChange, string, error) {
	rt, err := machinePauseTarget(ctx, h.Queries, workspace, task.OriginatorUserID, input.RuntimeID)
	if err != nil {
		return machinePauseChange{}, "", err
	}
	_, revision, err := machinePauseRevision(ctx, h.DB, rt, false)
	if err != nil {
		return machinePauseChange{}, "", err
	}
	state, err := h.Queries.GetMachineShutdownState(ctx, db.GetMachineShutdownStateParams{
		WorkspaceID: rt.WorkspaceID, DaemonID: rt.DaemonID.String,
	})
	name := rt.Name
	if rt.CustomName.Valid && rt.CustomName.String != "" {
		name = rt.CustomName.String
	}
	return machinePauseChange{input, name, rt.DaemonID.String, state.Running}, revision, err
}

func (h *Handler) currentMachinePausePreview(ctx context.Context, p db.AgentConfigProposal, task db.AgentTaskQueue) (*machinePauseChange, error) {
	var change machinePauseChange
	if json.Unmarshal(p.Changes, &change) != nil || !change.valid() {
		return nil, nil
	}
	rt, err := machinePauseTarget(ctx, h.Queries, p.WorkspaceID, task.OriginatorUserID, change.RuntimeID)
	if err != nil || rt.DaemonID.String != change.DaemonID {
		return nil, nil
	}
	_, revision, err := machinePauseRevision(ctx, h.DB, rt, false)
	if err != nil || revision != p.BeforeHash {
		return nil, nil
	}
	state, err := h.Queries.GetMachineShutdownState(ctx, db.GetMachineShutdownStateParams{
		WorkspaceID: rt.WorkspaceID, DaemonID: rt.DaemonID.String,
	})
	if err != nil {
		return nil, err
	}
	change.ActiveRuns = state.Running
	return &change, nil
}

func checkMachinePauseApproval(w http.ResponseWriter, ctx context.Context, q *db.Queries, conn dbExecutor, p db.AgentConfigProposal, task db.AgentTaskQueue, generation string, lock bool) (db.SetAgentRuntimesPausedParams, int, bool) {
	var change machinePauseChange
	var params db.SetAgentRuntimesPausedParams
	if json.Unmarshal(p.Changes, &change) == nil && change.valid() {
		rt, err := machinePauseTarget(ctx, q, p.WorkspaceID, task.OriginatorUserID, change.RuntimeID)
		if err == nil && rt.DaemonID.String == change.DaemonID {
			ids, revision, err := machinePauseRevision(ctx, conn, rt, lock)
			if service.IsLockNotAvailable(err) {
				writeError(w, http.StatusServiceUnavailable, "the machine is busy; try again")
				return params, 0, false
			}
			if err == nil && configApprovalCurrent(p, revision, generation) {
				params = db.SetAgentRuntimesPausedParams{ID: rt.ID, WorkspaceID: rt.WorkspaceID, DaemonID: rt.DaemonID, Paused: *change.Paused}
				if change.PauseReason != nil {
					params.PauseReason = pgtype.Text{String: *change.PauseReason, Valid: true}
				}
				return params, len(ids), true
			}
		}
	}
	writeError(w, http.StatusConflict, "the machine pause state or approval changed; file a new request")
	return params, 0, false
}
