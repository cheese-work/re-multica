package handler

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func denyPilot(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusForbidden, "credential purpose does not allow this operation")
}

// PilotRoutes is disjoint from the general daemon mux, including future routes.
func (h *Handler) PilotRoutes() http.Handler {
	routes := chi.NewRouter()
	routes.NotFound(denyPilot)
	routes.MethodNotAllowed(denyPilot)
	r := routes.With(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := *middleware.Pilot(r.Context())
			if id := chi.URLParam(r, "runtimeId"); id != "" && id != uuidToString(p.RuntimeID) {
				denyPilot(w, r)
				return
			}
			if id := chi.URLParam(r, "taskId"); id != "" {
				task, err := util.ParseUUID(id)
				if err != nil {
					denyPilot(w, r)
					return
				}
				p.TaskID = task
			}
			if err := h.checkPilotAccess(r.Context(), p); err != nil {
				denyPilot(w, r)
				return
			}
			next.ServeHTTP(w, r.WithContext(middleware.WithPilot(r.Context(), &p)))
		})
	})
	r.Post("/runtimes/{runtimeId}/tasks/claim", h.ClaimTaskByRuntime)
	r.Post("/tasks/claim", h.ClaimTasksByRuntime)
	r.Post("/claim", h.ClaimTasksByRuntime)
	r.Post("/tasks/{taskId}/start", h.StartTask)
	r.Get("/ws", h.DaemonWebSocket)
	r.Post("/heartbeat", h.pilotHeartbeat)
	r.Post("/deregister", h.pilotHeartbeat)
	r.Get("/runtimes/{runtimeId}/tasks/pending", h.ListPendingTasksByRuntime)
	r.Post("/runtimes/{runtimeId}/tasks/{taskId}/prepare-lease", h.ExtendTaskPrepareLease)
	r.Post("/runtimes/{runtimeId}/recover-orphans", h.RecoverOrphanedTasks)
	r.Get("/tasks/{taskId}/status", h.GetTaskStatus)
	r.Post("/tasks/{taskId}/progress", h.ReportTaskProgress)
	r.Post("/tasks/{taskId}/messages", h.ReportTaskMessages)
	r.Post("/tasks/{taskId}/complete", h.CompleteTask)
	r.Post("/tasks/{taskId}/fail", h.FailTask)
	r.Post("/tasks/{taskId}/usage", h.ReportTaskUsage)
	r.Post("/tasks/{taskId}/cancel-ack", h.AckTaskCancelled)
	r.Post("/tasks/{taskId}/process-cleanup-confirmed", h.ConfirmTaskProcessCleanup)
	r.Post("/tasks/{taskId}/supplements/claim", h.ClaimTaskSupplement)
	r.Post("/tasks/{taskId}/supplements/{commentId}/ack", h.AckTaskSupplement)
	r.Get("/tasks/{taskId}/gc-check", h.GetTaskGCCheck)
	r.Get("/issues/{issueId}/gc-check", h.GetIssueGCCheck)
	r.Post("/workspaces/{workspaceId}/gc-check", h.BatchWorkspaceGCCheck)
	r.Post("/workspaces/{workspaceId}/issues/gc-check", h.BatchIssueGCCheck)
	return routes
}

func daemonTaskResponse(t db.AgentTaskQueue, workspace string) AgentTaskResponse {
	if !t.PilotRuntimeID.Valid {
		return taskToResponse(t, workspace)
	}
	return AgentTaskResponse{ID: uuidToString(t.ID), AgentID: uuidToString(t.AgentID), RuntimeID: uuidToString(t.RuntimeID),
		WorkspaceID: workspace, IssueID: uuidToString(t.IssueID), Status: t.Status}
}

func (h *Handler) pilotAllowsTask(ctx context.Context, id pgtype.UUID) bool {
	if p := middleware.Pilot(ctx); p != nil {
		scope := *p
		scope.TaskID = id
		err := h.checkPilotAccess(ctx, scope)
		return err == nil
	}
	return true
}

func (h *Handler) pilotAllowsIssue(ctx context.Context, id pgtype.UUID) bool {
	if p := middleware.Pilot(ctx); p != nil {
		var ok bool
		err := h.DB.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_task_queue t JOIN agent_runtime r ON r.id=t.runtime_id
   WHERE t.issue_id=$1 AND r.id=$2 AND r.pilot_generation=$3 AND pilot_route_allows(t,r))`, id, p.RuntimeID, p.Generation).Scan(&ok)
		return err == nil && ok
	}
	return true
}

func (h *Handler) pilotBeat(ctx context.Context, p db.LockPilotAccessParams, id string) (*protocol.DaemonHeartbeatAckPayload, error) {
	if id != uuidToString(p.RuntimeID) {
		return nil, http.ErrNotSupported
	}
	if err := h.checkPilotAccess(ctx, p); err != nil {
		return nil, err
	}
	rt, err := h.Queries.GetAgentRuntime(ctx, p.RuntimeID)
	if err != nil {
		return nil, err
	}
	return &protocol.DaemonHeartbeatAckPayload{RuntimeID: id, Status: "ok"}, h.recordHeartbeat(ctx, rt, nil)
}

func (h *Handler) pilotHeartbeat(w http.ResponseWriter, r *http.Request) {
	p := middleware.Pilot(r.Context())
	id := uuidToString(p.RuntimeID)
	var req DaemonHeartbeatRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDaemonHeartbeatBodyBytes)).Decode(&req) != nil ||
		!(req.RuntimeID == id && len(req.RuntimeIDs) == 0 || req.RuntimeID == "" && len(req.RuntimeIDs) == 1 && req.RuntimeIDs[0] == id) {
		denyPilot(w, r)
		return
	}
	if r.URL.Path == "/api/daemon/deregister" {
		if h.setRuntimeOffline(r.Context(), p.RuntimeID, nil) != nil {
			denyPilot(w, r)
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	ack, err := h.pilotBeat(r.Context(), *p, id)
	if err != nil {
		denyPilot(w, r)
		return
	}
	if len(req.RuntimeIDs) == 0 {
		writeJSON(w, 200, ack)
		return
	}
	writeJSON(w, 200, protocol.DaemonHeartbeatBatchResponse{Status: "ok", Runtimes: []protocol.DaemonHeartbeatAckPayload{*ack}, NextHeartbeatMs: daemonHTTPHeartbeatInterval.Milliseconds()})
}

// Recheck after queueing, immediately before writing any application frame.
func (h *Handler) pilotFrame(ctx context.Context, p db.LockPilotAccessParams, frame []byte) (bool, error) {
	if err := h.checkPilotAccess(ctx, p); err != nil {
		return false, err
	}
	var m protocol.Message
	if err := json.Unmarshal(frame, &m); err != nil {
		return false, err
	}
	switch m.Type {
	case protocol.EventDaemonRPCResponse:
		// Another pin may keep the connection active after this run was revoked.
		var reply protocol.RPCResponsePayload
		if err := json.Unmarshal(m.Payload, &reply); err != nil {
			return false, err
		}
		if reply.Status == http.StatusOK {
			var body struct {
				Tasks []struct {
					ID     string
					TaskID string `json:"task_id"`
				}
			}
			if err := json.Unmarshal(reply.Body, &body); err != nil {
				return false, err
			}
			for _, row := range body.Tasks {
				task, err := util.ParseUUID(cmp.Or(row.ID, row.TaskID))
				if err != nil || !h.pilotAllowsTask(middleware.WithPilot(ctx, &p), task) {
					return false, http.ErrNotSupported
				}
			}
		}
		return true, nil
	case protocol.EventDaemonHeartbeatAck:
		return true, nil
	case protocol.EventDaemonTaskAvailable, protocol.EventDaemonTaskSupplementAvailable, protocol.EventDaemonTaskTerminal:
		var wake protocol.TaskAvailablePayload
		if json.Unmarshal(m.Payload, &wake) == nil && wake.RuntimeID == uuidToString(p.RuntimeID) {
			task, err := util.ParseUUID(wake.TaskID)
			return err == nil && h.pilotAllowsTask(middleware.WithPilot(ctx, &p), task), nil
		}
	}
	return false, nil
}

// The shared wire type includes non-optional result, error and receipt fields.
func pilotClaimWire(c AgentTaskResponse) map[string]any {
	return map[string]any{"id": c.ID, "agent_id": c.AgentID, "runtime_id": c.RuntimeID, "workspace_id": c.WorkspaceID,
		"workspace_slug": c.WorkspaceSlug, "issue_id": c.IssueID, "issue_title": c.IssueTitle, "project_id": c.ProjectID,
		"agent": c.Agent, "auth_token": c.AuthToken, "trigger_comment_id": c.TriggerCommentID, "trigger_comment_content": c.TriggerCommentContent,
		"coalesced_comments": c.CoalescedComments, "delivered_comment_ids": c.DeliveredCommentIDs, "status": c.Status, "dispatched_at": c.DispatchedAt, "start_claim_supported": c.StartClaimSupported}
}

// Retry transient row contention before dispatching a request or frame.
// Transactional checks retain NOWAIT to preserve the established lock order.
func (h *Handler) checkPilotAccess(ctx context.Context, scope db.LockPilotAccessParams) error {
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		_, err := h.Queries.LockPilotAccess(ctx, scope)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" || !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (h *Handler) pilotClaimComments(ctx context.Context, task db.AgentTaskQueue, workspace pgtype.UUID, claim *AgentTaskResponse) ([]pgtype.UUID, error) {
	ids := make([]pgtype.UUID, 0, len(task.CoalescedCommentIds)+1)
	for _, id := range append([]pgtype.UUID{task.TriggerCommentID}, task.CoalescedCommentIds...) {
		if !id.Valid || slices.Contains(ids, id) {
			continue
		}
		c, err := h.Queries.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: id, WorkspaceID: workspace})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if c.DeletedAt.Valid || c.IssueID != task.IssueID {
			continue
		}
		if id == task.TriggerCommentID {
			claim.TriggerCommentID, claim.TriggerCommentContent = uuidToPtr(id), c.Content
		} else {
			claim.CoalescedComments = append(claim.CoalescedComments, CoalescedCommentData{
				ID: uuidToString(id), ThreadID: uuidToString(c.ParentID), AuthorType: c.AuthorType, Content: c.Content,
			})
		}
		ids = append(ids, id)
	}
	return ids, nil
}
