package handler

import (
	"errors"
	"net/http"

	"github.com/multica-ai/multica/server/internal/connectedapps"
	"github.com/multica-ai/multica/server/internal/middleware"
)

func (h *Handler) CheckGA4Access(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !middleware.IsPrimaryLoginSession(r.Context()) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return
	}
	if !h.appsReady(w, r) {
		return
	}
	_, ws, manage, ok := h.appsMember(w, r)
	if !ok {
		return
	}
	if !manage {
		writeError(w, http.StatusForbidden, "team app management required")
		return
	}
	state, err := h.Queries.GetWorkspaceStop(r.Context(), ws)
	if err != nil || state.Stopped {
		writeError(w, http.StatusServiceUnavailable, "app reads unavailable")
		return
	}
	result, err := h.GA4.Check(r.Context(), ctxWorkspaceID(r.Context()))
	if errors.Is(err, connectedapps.ErrGA4Unavailable) {
		writeError(w, http.StatusNotFound, "Google Analytics unavailable")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "Could not check Google Analytics access")
		return
	}
	writeJSON(w, http.StatusOK, result)
}
