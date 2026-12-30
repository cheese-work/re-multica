package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const agentRuntimeOrderOperation = "agent.runtime-order.update.v1"

type runtimeOrderChange struct {
	AgentOwnerID pgtype.UUID   `json:"agent_owner_id"`
	Before       []pgtype.UUID `json:"before_runtime_order"`
	Order        []pgtype.UUID `json:"runtime_order"`
}

func parseRuntimeOrderIDs(values []string) ([]pgtype.UUID, error) {
	result := make([]pgtype.UUID, 0, len(values))
	if len(values) > maxRuntimeOrderEntries {
		return nil, errors.New("too many runtime order entries")
	}
	for _, value := range values {
		id := parseUUIDOrInvalid(value)
		if !id.Valid || slices.Contains(result, id) {
			return nil, errors.New("runtime_order requires distinct runtime IDs")
		}
		result = append(result, id)
	}
	return result, nil
}

// The typed operation reorders or removes saved entries without accepting
// launcher parameters. A human can add a new entry in Agent Settings.
func (h *Handler) runtimeOrderApprovalState(ctx context.Context, q *db.Queries, a db.Agent, order []pgtype.UUID, originator, approver pgtype.UUID) (runtimeOrderChange, string, error) {
	change := runtimeOrderChange{AgentOwnerID: a.OwnerID, Before: []pgtype.UUID{}, Order: order}
	stored, err := q.ListRuntimeOrderSettings(ctx, a.ID)
	if err != nil {
		return change, "", errors.New("could not read saved runtime settings")
	}
	currentArgs, err := h.agentCustomArgs(a)
	if err != nil {
		return change, "", errors.New("could not read saved runtime settings")
	}
	ws, err := q.GetWorkspace(ctx, a.WorkspaceID)
	if err != nil {
		return change, "", errors.New("could not read workspace fallback settings")
	}
	last, err := q.GetLastRuntimeMove(ctx, db.GetLastRuntimeMoveParams{AgentID: a.ID, AppliedOnly: true})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return change, "", errors.New("could not read the current fallback state")
	}
	fields := []any{agentRuntimeOrderOperation, a.WorkspaceID, runtimeFallbackEnabled(ws), last.ID,
		agentModelArgsRevision(a, agentConfigProposalState{Args: currentArgs})}
	for _, row := range stored {
		change.Before = append(change.Before, row.RuntimeID)
		entry := agentOnRuntimeOrderEntry(a, row)
		args, err := h.agentCustomArgs(entry)
		if err != nil {
			return change, "", errors.New("could not read saved runtime settings")
		}
		fields = append(fields, row.UpdatedAt, row.AuthorizedBy,
			agentModelArgsRevision(entry, agentConfigProposalState{Args: args}))
	}
	if len(order) > 0 && !slices.Contains(order, a.RuntimeID) {
		return change, "", errors.New("include the current runtime or submit [] to clear the order")
	}
	for _, id := range order {
		if !slices.Contains(change.Before, id) {
			return change, "", errors.New("runtime_order may only include existing entries")
		}
		rt, err := q.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{ID: id, WorkspaceID: a.WorkspaceID})
		if err != nil || rt.PilotGeneration.Valid || rt.Provider == "qoder_cloud" || !service.RuntimeAllowsUser(rt, a.OwnerID) ||
			!service.RuntimeAllowsUser(rt, originator) || (approver.Valid && !service.RuntimeAllowsUser(rt, approver)) {
			return change, "", errors.New("runtime access changed or is unavailable")
		}
		fields = append(fields, id, rt.Provider, rt.OwnerID, rt.Visibility, rt.SharedWith)
	}
	current, _ := json.Marshal(fields)
	return change, sha256Hex(string(current)), nil
}

func (h *Handler) checkRuntimeOrderApproval(w http.ResponseWriter, r *http.Request, q *db.Queries, tx dbExecutor, p db.AgentConfigProposal, target db.Agent, task db.AgentTaskQueue, member db.Member, generation string) (approvedAgentSettings, bool) {
	if target.WorkspaceID != p.WorkspaceID || !canProposeAgentSettings(r.Context(), q, target, task.OriginatorUserID) {
		writeError(w, http.StatusNotFound, "configuration proposal not found")
		return approvedAgentSettings{}, false
	}
	var change runtimeOrderChange
	stale := func() (approvedAgentSettings, bool) {
		writeError(w, http.StatusConflict, "runtime order proposal is no longer current")
		return approvedAgentSettings{}, false
	}
	if json.Unmarshal(p.Changes, &change) != nil || change.Order == nil || len(change.Order) > maxRuntimeOrderEntries {
		return stale()
	}
	if tx != nil {
		if _, err := tx.Exec(r.Context(), `SELECT 1 FROM agent_runtime WHERE workspace_id = $1 AND id = ANY($2::uuid[]) ORDER BY id FOR SHARE NOWAIT`, p.WorkspaceID, change.Order); err != nil {
			return stale()
		}
	}
	_, current, err := h.runtimeOrderApprovalState(r.Context(), q, target, change.Order, task.OriginatorUserID, member.UserID)
	if err != nil || !configApprovalCurrent(p, current, generation) {
		return stale()
	}
	return approvedAgentSettings{runtimeOrder: &change.Order}, true
}
