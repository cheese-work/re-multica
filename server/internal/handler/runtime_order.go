package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/agentsecret"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const maxRuntimeOrderEntries = 10

// RuntimeOrderEntry is one runtime of an agent's ordered list, with the
// settings the agent uses there.
type RuntimeOrderEntry struct {
	RuntimeID     string   `json:"runtime_id"`
	Model         string   `json:"model"`
	ThinkingLevel string   `json:"thinking_level"`
	ServiceTier   string   `json:"service_tier"`
	CustomArgs    []string `json:"custom_args"`
	// Blocked says why the entry cannot take work now ("" when it can), and
	// Since when the sweep last saw that change. Both are ignored on write.
	Blocked string `json:"blocked"`
	Since   string `json:"since"`
	// KeepSettings, on write only, leaves the settings of a listed entry as the
	// server has them now and ignores the ones sent. A client sets it for an
	// entry nobody edited, so a list loaded earlier cannot undo a newer change.
	KeepSettings bool `json:"keep_settings,omitempty"`
}

type RuntimeMoveResponse struct {
	FromRuntimeID *string `json:"from_runtime_id"`
	ToRuntimeID   string  `json:"to_runtime_id"`
	Reason        string  `json:"reason"`
	Applied       bool    `json:"applied"`
	CreatedAt     string  `json:"created_at"`
}

type RuntimeOrderResponse struct {
	// Enabled is the workspace switch. When off, moves are only recorded.
	Enabled bool `json:"enabled"`
	// Held means a person changed the runtime after the order was saved, so
	// automatic moves wait until the order is saved again.
	Held     bool                 `json:"held"`
	Entries  []RuntimeOrderEntry  `json:"entries"`
	LastMove *RuntimeMoveResponse `json:"last_move"`
}

func (h *Handler) runtimeOrder(ctx context.Context, a db.Agent) (RuntimeOrderResponse, error) {
	out := RuntimeOrderResponse{Entries: []RuntimeOrderEntry{}}
	ws, err := h.Queries.GetWorkspace(ctx, a.WorkspaceID)
	if err != nil {
		return out, err
	}
	out.Enabled = runtimeFallbackEnabled(ws)
	health, err := h.Queries.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
		AgentID: a.ID, WorkspaceID: a.WorkspaceID, Now: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	if err != nil {
		return out, err
	}
	stored, err := h.Queries.ListRuntimeOrderSettings(ctx, a.ID)
	if err != nil {
		return out, err
	}
	for i, s := range stored {
		// The agent row is the truth for the entry it runs on.
		view := a
		if s.RuntimeID != a.RuntimeID {
			view = agentOnRuntimeOrderEntry(a, s)
		}
		args, err := h.agentCustomArgs(view)
		if err != nil {
			return out, err
		}
		entry := RuntimeOrderEntry{RuntimeID: uuidToString(s.RuntimeID), Model: view.Model.String,
			ThinkingLevel: view.ThinkingLevel.String, ServiceTier: view.ServiceTier.String, CustomArgs: args}
		if i < len(health) && health[i].RuntimeID == s.RuntimeID {
			entry.Blocked = service.RuntimeFallbackBlocked(health[i])
			entry.Since = health[i].HealthChangedAt.Time.UTC().Format(time.RFC3339)
		}
		out.Entries = append(out.Entries, entry)
	}
	for _, appliedOnly := range []bool{true, false} {
		last, err := h.Queries.GetLastRuntimeMove(ctx, db.GetLastRuntimeMoveParams{AgentID: a.ID, AppliedOnly: appliedOnly})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return out, err
		}
		if appliedOnly {
			out.Held = last.Reason == service.RuntimeMoveManual
		}
		out.LastMove = runtimeMoveResponse(last)
	}
	return out, nil
}

// ListedRuntimeOrder is the part of an agent's runtime order the agent list
// shows. It carries no launch settings or arguments.
type ListedRuntimeOrder struct {
	Enabled  bool                 `json:"enabled"`
	Held     bool                 `json:"held"`
	Entries  []ListedRuntimeEntry `json:"entries"`
	LastMove *RuntimeMoveResponse `json:"last_move"`
}

type ListedRuntimeEntry struct {
	RuntimeID string `json:"runtime_id"`
	Model     string `json:"model"`
	Blocked   string `json:"blocked"`
}

// listedRuntimeOrders reads the orders of many agents of one workspace at once.
// Every given agent gets a value, so "no order" differs from "not shown".
func (h *Handler) listedRuntimeOrders(ctx context.Context, ws db.Workspace, agents []db.Agent) (map[pgtype.UUID]*ListedRuntimeOrder, error) {
	enabled := runtimeFallbackEnabled(ws)
	out := make(map[pgtype.UUID]*ListedRuntimeOrder, len(agents))
	current := make(map[pgtype.UUID]db.Agent, len(agents))
	ids := make([]pgtype.UUID, 0, len(agents))
	for _, a := range agents {
		out[a.ID] = &ListedRuntimeOrder{Enabled: enabled, Entries: []ListedRuntimeEntry{}}
		current[a.ID] = a
		ids = append(ids, a.ID)
	}
	rows, err := h.Queries.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
		WorkspaceID: ws.ID, Now: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		order, ok := out[row.AgentID]
		if !ok {
			continue
		}
		model := row.Model
		// The agent row is the truth for the entry it runs on.
		if row.RuntimeID == row.CurrentRuntimeID {
			model = current[row.AgentID].Model
		}
		order.Entries = append(order.Entries, ListedRuntimeEntry{RuntimeID: uuidToString(row.RuntimeID),
			Model: model.String, Blocked: service.RuntimeFallbackBlocked(row)})
	}
	moves, err := h.Queries.ListLastRuntimeMoves(ctx, ids)
	if err != nil {
		return nil, err
	}
	// As the single-agent read: the newest applied move decides the hold, and a
	// newer recorded-only move is the one reported.
	latest := map[pgtype.UUID]db.AgentRuntimeMove{}
	for _, move := range moves {
		if move.Applied {
			out[move.AgentID].Held = move.Reason == service.RuntimeMoveManual
		}
		if seen, ok := latest[move.AgentID]; !ok || move.CreatedAt.Time.After(seen.CreatedAt.Time) {
			latest[move.AgentID] = move
		}
	}
	for agentID, move := range latest {
		out[agentID].LastMove = runtimeMoveResponse(move)
	}
	return out, nil
}

func runtimeFallbackEnabled(ws db.Workspace) bool {
	var settings struct {
		Enabled bool `json:"runtime_fallback_enabled"`
	}
	_ = json.Unmarshal(ws.Settings, &settings)
	return settings.Enabled
}

func runtimeMoveResponse(move db.AgentRuntimeMove) *RuntimeMoveResponse {
	return &RuntimeMoveResponse{FromRuntimeID: uuidToPtr(move.FromRuntimeID), ToRuntimeID: uuidToString(move.ToRuntimeID),
		Reason: move.Reason, Applied: move.Applied, CreatedAt: move.CreatedAt.Time.UTC().Format(time.RFC3339)}
}

func (h *Handler) writeRuntimeOrder(w http.ResponseWriter, r *http.Request, a db.Agent) {
	out, err := h.runtimeOrder(r.Context(), a)
	if err != nil {
		slog.Warn("load runtime order failed", append(logger.RequestAttrs(r), "error", err, "agent_id", uuidToString(a.ID))...)
		writeError(w, http.StatusInternalServerError, "failed to load the runtime order")
		return
	}
	for i := range out.Entries {
		out.Entries[i].CustomArgs, _ = agentsecret.MaskArgs(out.Entries[i].CustomArgs)
	}
	writeJSON(w, http.StatusOK, out)
}

// GetAgentRuntimeOrder handles GET /api/agents/{id}/runtime-order.
func (h *Handler) GetAgentRuntimeOrder(w http.ResponseWriter, r *http.Request) {
	a, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "id"))
	if ok && h.canManageAgent(w, r, a) {
		h.writeRuntimeOrder(w, r, a)
	}
}

// PutAgentRuntimeOrder handles PUT /api/agents/{id}/runtime-order: it replaces
// the whole list, and an empty list turns the fallback off. The caller becomes
// the member later automatic moves act for, so they need access to every entry
// themselves. Saving also ends the hold a manual runtime change put in place.
func (h *Handler) PutAgentRuntimeOrder(w http.ResponseWriter, r *http.Request) {
	a, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "id"))
	if !ok || !h.canManageAgent(w, r, a) {
		return
	}
	member, ok := h.workspaceMember(w, r, uuidToString(a.WorkspaceID))
	if !ok || !h.requireAgentExecutionWriter(w, r, a, member) {
		return
	}
	var req struct {
		Entries []RuntimeOrderEntry `json:"entries"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Entries == nil {
		writeError(w, http.StatusBadRequest, "entries is required")
		return
	}
	if len(req.Entries) > maxRuntimeOrderEntries {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("an agent can list at most %d runtimes", maxRuntimeOrderEntries))
		return
	}
	current, err := h.runtimeOrder(r.Context(), a)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load the runtime order")
		return
	}
	inUse := RuntimeOrderEntry{Model: a.Model.String, ThinkingLevel: a.ThinkingLevel.String, ServiceTier: a.ServiceTier.String}
	if inUse.CustomArgs, err = h.agentCustomArgs(a); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load the agent's settings")
		return
	}
	stored := map[string]RuntimeOrderEntry{}
	for _, e := range current.Entries {
		stored[e.RuntimeID] = e
	}
	stored[uuidToString(a.RuntimeID)] = inUse
	rows := make([]db.UpsertRuntimeOrderEntryParams, 0, len(req.Entries))
	keep := make([]pgtype.UUID, 0, len(req.Entries))
	hasCurrent, keepCurrent := false, false
	for i, e := range req.Entries {
		runtimeID, ok := parseUUIDOrBadRequest(w, e.RuntimeID, "runtime_id")
		if !ok {
			return
		}
		for _, seen := range keep {
			if seen == runtimeID {
				writeError(w, http.StatusBadRequest, "a runtime can be listed only once")
				return
			}
		}
		runtime, err := h.Queries.GetAgentRuntimeForWorkspace(r.Context(), db.GetAgentRuntimeForWorkspaceParams{ID: runtimeID, WorkspaceID: a.WorkspaceID})
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid runtime_id")
			return
		}
		if !h.canUseRuntimeForAgent(r, member, runtime) {
			writeError(w, http.StatusForbidden, errAgentRuntimePrivate.Error())
			return
		}
		if !service.RuntimeAllowsUser(runtime, a.OwnerID) {
			writeError(w, http.StatusForbidden, errAgentOwnerNoRuntimeAccess.Error())
			return
		}
		known, listed := stored[uuidToString(runtimeID)]
		keepSettings := e.KeepSettings && listed
		if keepSettings {
			e = known
		} else if !listed {
			// A runtime added to the order may already have arguments from a manual move.
			known.CustomArgs, err = h.runtimeArgs(r.Context(), h.Queries, a, runtimeID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to read existing custom_args")
				return
			}
			if e.CustomArgs == nil || (e.KeepSettings && len(e.CustomArgs) == 0) {
				e.CustomArgs = known.CustomArgs
			}
		}
		e.Model = strings.TrimSpace(e.Model)
		args := agentsecret.RestoreMaskedArgs(e.CustomArgs, known.CustomArgs)
		if err := h.validateRuntimeSettings(r.Context(), runtime, e.Model, e.ThinkingLevel, e.ServiceTier, args); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if runtime.Provider == "qoder_cloud" {
			writeError(w, http.StatusBadRequest, "a managed cloud runtime cannot be part of an ordered list")
			return
		}
		if args == nil {
			args = []string{}
		}
		raw, _ := json.Marshal(args)
		plain, sealed, err := h.sealAgentCustomArgs(a.WorkspaceID, raw)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to encrypt agent settings")
			return
		}
		keep = append(keep, runtimeID)
		if runtimeID == a.RuntimeID {
			hasCurrent, keepCurrent = true, keepSettings
		}
		rows = append(rows, db.UpsertRuntimeOrderEntryParams{AgentID: a.ID, RuntimeID: runtimeID, WorkspaceID: a.WorkspaceID, Position: int32(i),
			Model: strToText(e.Model), ThinkingLevel: strToText(e.ThinkingLevel), ServiceTier: strToText(e.ServiceTier),
			CustomArgs: plain, CustomArgsSealed: sealed, AuthorizedBy: member.UserID})
	}
	if len(rows) > 0 && !hasCurrent {
		writeError(w, http.StatusBadRequest, "the list must include the runtime the agent uses now")
		return
	}
	updated, err := h.TaskService.SaveRuntimeOrder(r.Context(), a, rows, keep, keepCurrent, h.runtimeArgs)
	switch {
	case errors.Is(err, service.ErrSwitchRuntimeInvalid):
		writeError(w, http.StatusBadRequest, "choose a runtime for the agent first")
		return
	case errors.Is(err, service.ErrSwitchFenced):
		writeError(w, http.StatusConflict, "the agent's runtime changed while you were editing; reload and try again")
		return
	case err != nil:
		slog.Warn("save runtime order failed", append(logger.RequestAttrs(r), "error", err, "agent_id", uuidToString(a.ID))...)
		writeError(w, http.StatusInternalServerError, "failed to save the runtime order")
		return
	}
	h.writeRuntimeOrder(w, r, updated)
}
