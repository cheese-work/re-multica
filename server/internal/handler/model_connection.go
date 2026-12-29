package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/modelconnection"
)

func (h *Handler) GetModelConnection(w http.ResponseWriter, r *http.Request) {
	workspace, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	member, ok := h.requireWorkspaceMember(w, r, uuidToString(workspace), "workspace not found")
	if !ok {
		return
	}
	canManage := capability.Can(member.Role, capability.AppConnectionManage, capability.Resource{Visible: true})
	if !canManage {
		writeJSON(w, http.StatusOK, map[string]bool{"can_manage": false})
		return
	}
	connection, err := h.ModelConnections.Get(r.Context(), workspace)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "model connection unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		modelconnection.Connection
		CanManage bool `json:"can_manage"`
	}{connection, true})
}

func (h *Handler) PutModelConnection(w http.ResponseWriter, r *http.Request) {
	workspace, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	if !h.requireWorkspaceCapability(w, r, uuidToString(workspace), capability.AppConnectionManage) {
		return
	}
	if h.ModelConnections == nil {
		writeError(w, http.StatusServiceUnavailable, "model connections are unavailable")
		return
	}
	var input struct {
		RuntimeID  string `json:"runtime_id"`
		Credential string `json:"credential"`
		Enabled    bool   `json:"enabled"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&input) != nil ||
		len(input.Credential) > 2048 || strings.ContainsAny(input.Credential, " \t\r\n\x00") {
		writeError(w, http.StatusBadRequest, "invalid model connection settings")
		return
	}
	if !input.Enabled && input.RuntimeID == "" && input.Credential == "" {
		if err := h.ModelConnections.Disable(r.Context(), workspace); err != nil {
			writeError(w, http.StatusInternalServerError, "could not disable model connection")
			return
		}
		h.GetModelConnection(w, r)
		return
	}
	runtime, ok := parseUUIDOrBadRequest(w, input.RuntimeID, "runtime_id")
	if !ok {
		return
	}
	if err := h.ModelConnections.Save(r.Context(), workspace, runtime, uuidToString(workspace), input.Credential, input.Enabled); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusBadRequest, "select an enrolled Claude runtime and supply its connection key")
		} else {
			writeError(w, http.StatusServiceUnavailable, "could not save model connection")
		}
		return
	}
	h.GetModelConnection(w, r)
}

func (h *Handler) TestModelConnection(w http.ResponseWriter, r *http.Request) {
	workspace, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	if !h.requireWorkspaceCapability(w, r, uuidToString(workspace), capability.AppConnectionManage) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{
		"ok": h.ModelConnections != nil && h.ModelConnections.Test(r.Context(), workspace, uuidToString(workspace)),
	})
}

func (h *Handler) ModelSource(w http.ResponseWriter, r *http.Request) {
	task, ok := h.loadTaskForUser(w, r)
	if !ok {
		return
	}
	source, err := h.ModelConnections.Source(r.Context(), task.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "model source unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"source": source})
}

func (h *Handler) ControlModelLease(w http.ResponseWriter, r *http.Request) {
	if h.ModelConnections == nil {
		http.NotFound(w, r)
		return
	}
	task, workspaceID, ok := h.requireDaemonTaskAccessWithWorkspace(w, r, chi.URLParam(r, "taskId"))
	if !ok {
		return
	}
	var input struct {
		Claim  string `json:"dispatched_at"`
		Action string `json:"action"`
		Token  string `json:"token"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input) != nil {
		writeError(w, http.StatusBadRequest, "invalid model lease request")
		return
	}
	claim, err := time.Parse(time.RFC3339Nano, input.Claim)
	if err != nil || !task.DispatchedAt.Valid || !task.DispatchedAt.Time.Equal(claim) {
		writeError(w, http.StatusConflict, "model lease claim is stale")
		return
	}
	var token string
	switch input.Action {
	case "open":
		workspace, valid := parseUUIDOrBadRequest(w, workspaceID, "workspace_id")
		if !valid {
			return
		}
		token, err = h.ModelConnections.Open(r.Context(), workspace, task.RuntimeID, task.ID, claim, workspaceID)
	case "renew":
		err = h.ModelConnections.Renew(r.Context(), task.ID, task.RuntimeID, claim, input.Token)
	case "close":
		err = h.ModelConnections.Close(r.Context(), task.ID, task.RuntimeID, claim, input.Token)
	default:
		writeError(w, http.StatusBadRequest, "invalid model lease action")
		return
	}
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, pgx.ErrNoRows) {
			status = http.StatusConflict
		}
		writeError(w, status, "model lease is unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"token": token})
}
