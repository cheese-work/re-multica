package handler

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) projectReadVolumeReports(r *http.Request, workspace pgtype.UUID, items []InboxItemResponse) {
	for i := range items {
		h.projectReadVolumeReport(r, workspace, &items[i])
	}
}

func (h *Handler) projectReadVolumeReport(r *http.Request, workspace pgtype.UUID, item *InboxItemResponse) {
	if item.Type != inbox.TypeReadVolumeAlert {
		return
	}
	report, ok := inbox.ParseReadVolumeReport(item.Details)
	if !ok {
		item.Details = nil
		return
	}
	runID := report.TaskID
	report.TaskID, report.AgentName, report.IssueKey = "", "", ""
	report.ViewerIsReader = item.ActorID != nil && *item.ActorID == requestUserID(r)
	defer func() { item.Details = report.Details() }()
	taskID, err := util.ParseUUID(runID)
	if err != nil || !h.taskRunAccessForRequest(r, uuidToString(workspace)).detail {
		return
	}
	w := &inboxVisibilityResponse{header: make(http.Header)}
	task, visible := h.loadTaskByIDForUser(w, r, taskID)
	if !visible {
		return
	}
	if task.IssueID.Valid {
		issue, ok := h.loadIssueForUserWithDescription(w, r, uuidToString(task.IssueID), false)
		if !ok {
			return
		}
		report.IssueKey = fmt.Sprintf("%s-%d", h.getIssuePrefix(r.Context(), workspace), issue.Number)
	}
	report.TaskID = runID
	agent, err := h.Queries.GetAgentInWorkspace(r.Context(), db.GetAgentInWorkspaceParams{ID: task.AgentID, WorkspaceID: workspace})
	if err == nil {
		actorType, actorID := h.resolveActor(r, requestUserID(r), uuidToString(workspace))
		if h.canAccessPrivateAgent(r.Context(), agent, actorType, actorID, uuidToString(workspace)) {
			report.AgentName = agent.Name
		}
	}
}

// Inbox retains the alert even when its linked resource is inaccessible.
type inboxVisibilityResponse struct{ header http.Header }

func (w *inboxVisibilityResponse) Header() http.Header       { return w.header }
func (*inboxVisibilityResponse) WriteHeader(int)             {}
func (*inboxVisibilityResponse) Write(p []byte) (int, error) { return len(p), nil }
