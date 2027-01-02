package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func (h *Handler) ReportTaskSandboxLaunch(w http.ResponseWriter, r *http.Request) {
	task, ok := h.requireDaemonTaskAccess(w, r, chi.URLParam(r, "taskId"))
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 512)
	var report protocol.SandboxLaunch
	if json.NewDecoder(r.Body).Decode(&report) != nil || !report.Valid() {
		writeError(w, http.StatusBadRequest, "invalid sandbox launch report")
		return
	}
	saved, _ := json.Marshal(report)
	if err := h.Queries.RecordTaskSandboxLaunch(r.Context(), db.RecordTaskSandboxLaunchParams{
		ID: task.ID, RuntimeID: task.RuntimeID, Report: saved,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save sandbox launch report")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func taskSandboxLaunch(taskID string, data []byte) *protocol.SandboxLaunch {
	var snapshot struct {
		Launch struct {
			protocol.SandboxLaunch
			TaskID string `json:"task_id"`
		} `json:"sandbox_launch"`
	}
	if json.Unmarshal(data, &snapshot) != nil || snapshot.Launch.TaskID != taskID || !snapshot.Launch.Valid() {
		return nil
	}
	return &snapshot.Launch.SandboxLaunch
}
