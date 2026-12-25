package handler

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// machineShutdownResponse says what still needs a machine. It is safe to shut
// down only when nothing runs, nothing here takes work, and no other workspace
// uses it.
type machineShutdownResponse struct {
	Running    int64 `json:"running"`
	TakingWork bool  `json:"taking_work"`
	Elsewhere  bool  `json:"elsewhere"`
}

// GetMachineShutdownState answers for whoever may pause the runtime. The
// workspace task snapshot cannot: it hides private agents and other workspaces.
func (h *Handler) GetMachineShutdownState(w http.ResponseWriter, r *http.Request) {
	rt, member, ok := h.loadRuntimeForRequest(w, r, obsmetrics.RuntimeLookupSourceRuntimeAPI, chi.URLParam(r, "runtimeId"))
	if !ok {
		return
	}
	if !h.canEditRuntime(r, member, rt) {
		writeError(w, http.StatusForbidden, "you can only check your own runtimes")
		return
	}
	if !rt.DaemonID.Valid {
		writeError(w, http.StatusConflict, "this runtime has no machine")
		return
	}
	state, err := h.Queries.GetMachineShutdownState(r.Context(), db.GetMachineShutdownStateParams{
		WorkspaceID: rt.WorkspaceID,
		DaemonID:    rt.DaemonID.String,
	})
	if err != nil {
		if writeQueryCancellation(w, r, err) {
			return
		}
		slog.Error("GetMachineShutdownState failed", "error", err, "runtime_id", uuidToString(rt.ID))
		writeError(w, http.StatusInternalServerError, "failed to check the machine")
		return
	}
	writeJSON(w, http.StatusOK, machineShutdownResponse{Running: state.Running, TakingWork: state.TakingWork, Elsewhere: state.Elsewhere})
}
