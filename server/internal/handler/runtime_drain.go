package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/capability"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// drainMessage is added to a run that has to leave its machine. The run that
// takes over reads the same comments, so it names who it is for.
const drainMessage = "This machine is about to be shut down. To the run that is working now: push your work or save it where another machine can reach it, post a comment that says what is done and what is left, then finish. Do not start anything new. A new run on another machine continues from your comment."

// States of a run on a machine that is being drained.
const (
	drainRunning  = "running"  // still here, not handed over
	drainMoving   = "moving"   // told to finish; its next run is queued
	drainMoved    = "moved"    // ended here, and its next run is on another machine
	drainFinished = "finished" // ended here with nothing left to move
)

// Why a running run stays until it finishes.
const (
	drainStaysNotIssue    = "not_an_issue" // chat and other runs without an issue
	drainStaysCannotSteer = "cannot_steer" // not started, a triage run, or its CLI takes no messages
	drainStaysFollowUp    = "follow_up"    // the agent's next run on the issue is queued already
	drainStaysNoBackup    = "no_backup"
	drainStaysNoAccess    = "no_access"
	drainStaysFolder      = "project_folder" // its next run would wait for the folder here
)

type machineRunResponse struct {
	TaskID          string  `json:"task_id"`
	AgentID         string  `json:"agent_id"`
	IssueID         *string `json:"issue_id"`
	IssueNumber     *int32  `json:"issue_number"`
	IssueTitle      *string `json:"issue_title"`
	State           string  `json:"state"`
	BackupRuntimeID *string `json:"backup_runtime_id"`
	StaysReason     string  `json:"stays_reason,omitempty"`
}

// GetMachineRuns lists the runs on a machine the caller may pause, and where
// each would go.
func (h *Handler) GetMachineRuns(w http.ResponseWriter, r *http.Request) {
	if rt, member, ok := h.loadOwnMachine(w, r); ok {
		h.writeMachineRuns(w, r, rt, member, nil)
	}
}

// DrainMachine pauses a machine and hands its runs to backup machines. Nothing
// is cancelled: each run is asked to save its work and finish, and a rerun
// queued behind it moves with the agent. A run that cannot move finishes here.
// Calling it again retries only the runs that were not handed over. An optional
// task_id moves that run alone.
func (h *Handler) DrainMachine(w http.ResponseWriter, r *http.Request) {
	rt, member, ok := h.loadOwnMachine(w, r)
	if !ok {
		return
	}
	// After the lookup, so a runtime of another workspace stays "not found".
	if isMachineCredentialActor(r) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return
	}
	var body struct {
		TaskID *string `json:"task_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	only := pgtype.UUID{}
	if body.TaskID != nil {
		if only, ok = parseUUIDOrBadRequest(w, *body.TaskID, "task_id"); !ok {
			return
		}
	}
	paused := true
	req := UpdateAgentRuntimeRequest{Paused: &paused, PauseReason: textToPtr(rt.PauseReason), ApplyToMachine: true}
	if _, err := h.setRuntimesPaused(r.Context(), rt, member, req); err != nil {
		slog.Error("DrainMachine: pause failed", "error", err, "runtime_id", uuidToString(rt.ID))
		writeError(w, http.StatusInternalServerError, "failed to pause the machine")
		return
	}
	h.publish(protocol.EventDaemonRegister, uuidToString(rt.WorkspaceID), "member", uuidToString(member.UserID), map[string]any{"action": "update"})
	h.writeMachineRuns(w, r, rt, member, func(task db.AgentTaskQueue) bool { return !only.Valid || task.ID == only })
}

// loadOwnMachine loads a runtime with a machine that the caller may pause.
func (h *Handler) loadOwnMachine(w http.ResponseWriter, r *http.Request) (db.AgentRuntime, db.Member, bool) {
	rt, member, ok := h.loadRuntimeForRequest(w, r, obsmetrics.RuntimeLookupSourceRuntimeAPI, chi.URLParam(r, "runtimeId"))
	if !ok {
		return rt, member, false
	}
	if !h.canEditRuntime(r, member, rt) {
		writeError(w, http.StatusForbidden, "you can only do this on your own runtimes")
		return rt, member, false
	}
	if !rt.DaemonID.Valid {
		writeError(w, http.StatusConflict, "this runtime has no machine")
		return rt, member, false
	}
	return rt, member, true
}

func (h *Handler) writeMachineRuns(w http.ResponseWriter, r *http.Request, rt db.AgentRuntime, member db.Member, move func(db.AgentTaskQueue) bool) {
	runs, err := h.machineRuns(r, rt, member, move)
	if err != nil {
		if writeQueryCancellation(w, r, err) {
			return
		}
		slog.Error("list machine runs failed", "error", err, "runtime_id", uuidToString(rt.ID))
		writeError(w, http.StatusInternalServerError, "failed to list the runs on this machine")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// machineRuns lists the runs and hands over those that move picks, if any.
func (h *Handler) machineRuns(r *http.Request, rt db.AgentRuntime, member db.Member, move func(db.AgentTaskQueue) bool) ([]machineRunResponse, error) {
	ctx, wsID := r.Context(), uuidToString(rt.WorkspaceID)
	params := db.ListMachineRunsParams{WorkspaceID: rt.WorkspaceID, DaemonID: rt.DaemonID.String}
	params.OwnerID = machineRuntimeOwnerFilter(member, capability.RunReadAny)
	hidden, err := h.hiddenProjects(r, wsID)
	if err != nil {
		return nil, err
	}
	runtimes, err := h.Queries.ListAgentRuntimes(ctx, rt.WorkspaceID)
	if err != nil {
		return nil, err
	}
	var leaving []pgtype.UUID
	for _, other := range runtimes {
		if other.DaemonID == rt.DaemonID && (!params.OwnerID.Valid || other.OwnerID == params.OwnerID) {
			leaving = append(leaving, other.ID)
		}
	}
	rows, err := h.Queries.ListMachineRuns(ctx, params)
	if err != nil {
		return nil, err
	}
	tasks := make([]db.AgentTaskQueue, len(rows))
	for i, row := range rows {
		tasks[i] = row.AgentTaskQueue
	}
	projects, err := projectaccess.TasksProjects(ctx, h.Queries, tasks)
	if err != nil {
		return nil, err
	}
	runs := []machineRunResponse{}
	for i, row := range rows {
		if !hidden.CanSeeProjects(projects[i]) || !h.canAccessPrivateAgent(ctx, row.Agent, "member", uuidToString(member.UserID), wsID) {
			continue
		}
		run, err := h.machineRun(ctx, row, member, leaving)
		if err != nil {
			return nil, err
		}
		if move != nil && move(row.AgentTaskQueue) && row.Paused && run.State == drainRunning && run.StaysReason == "" && h.drainRun(r, row.AgentTaskQueue, member) {
			run.State = drainMoving
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// machineRun says where one run stands, from its row alone: the drain keeps no
// state of its own.
func (h *Handler) machineRun(ctx context.Context, row db.ListMachineRunsRow, member db.Member, leaving []pgtype.UUID) (machineRunResponse, error) {
	task := row.AgentTaskQueue
	run := machineRunResponse{
		TaskID: uuidToString(task.ID), AgentID: uuidToString(task.AgentID), IssueID: uuidToPtr(task.IssueID),
		IssueNumber: int4ToPtr(row.IssueNumber), IssueTitle: textToPtr(row.IssueTitle), State: drainRunning,
	}
	ended := task.CompletedAt.Valid
	if ended && !row.NextID.Valid {
		run.State = drainFinished
		return run, nil
	}
	backup, err := h.TaskService.BackupRuntime(ctx, row.Agent, leaving)
	if err != nil {
		return run, err
	}
	if row.NextID.Valid {
		run.State = drainMoving
		if !slices.Contains(leaving, row.NextRuntimeID) {
			backup = row.NextRuntimeID
			if ended {
				run.State = drainMoved
			}
		}
	}
	run.BackupRuntimeID = uuidToPtr(backup)
	if row.NextID.Valid {
		return run, nil
	}
	userID := uuidToString(member.UserID)
	switch {
	case !task.IssueID.Valid:
		run.StaysReason = drainStaysNotIssue
	case task.Status != "running" || !row.CanSteer || service.IsTriageTask(task):
		run.StaysReason = drainStaysCannotSteer
	case row.HasPending:
		run.StaysReason = drainStaysFollowUp
	case !h.canInvokeAgent(ctx, row.Agent, "member", userID, userID, uuidToString(row.Agent.WorkspaceID)):
		run.StaysReason = drainStaysNoAccess
	default:
		stays, err := h.Queries.RunStaysWithProjectFolder(ctx, db.RunStaysWithProjectFolderParams{
			AgentID: task.AgentID, IssueID: task.IssueID, BackupRuntimeID: backup,
		})
		if err != nil {
			return run, err
		}
		// No backup comes last, so that it means a backup is all that is missing.
		if stays {
			run.StaysReason = drainStaysFolder
		} else if !backup.Valid {
			run.StaysReason = drainStaysNoBackup
		}
	}
	return run, nil
}

// drainRun hands a run over. The message to the running turn is the member's
// comment, so it records how the drain was asked.
func (h *Handler) drainRun(r *http.Request, task db.AgentTaskQueue, member db.Member) bool {
	source, label := commentOrigin(r, "member")
	return h.handOverRun(r.Context(), task, member, source, label)
}

// handOverRun queues the run that takes over and asks the running one to finish.
// The task was read before other runs were handed over, so it may have changed.
func (h *Handler) handOverRun(ctx context.Context, task db.AgentTaskQueue, member db.Member, source, label pgtype.Text) bool {
	// A client that disconnects must not leave a run half handed over.
	ctx = context.WithoutCancel(ctx)
	var asked *db.CreateTaskSupplementRow
	_, err := h.TaskService.HandOverRun(ctx, task, member.UserID, func(q *db.Queries) error {
		// The run's own id is the request id: a run is asked once, however often
		// the machine is drained.
		created, err := q.CreateTaskSupplement(ctx, db.CreateTaskSupplementParams{
			TaskID: task.ID, IssueID: task.IssueID, WorkspaceID: member.WorkspaceID,
			AuthorID: member.UserID, Content: drainMessage, ClientRequestID: task.ID,
			ActorSource: source, ActorSourceLabel: label,
		})
		asked = &created
		return err
	})
	if err != nil {
		slog.Info("drain: run not handed over", "task_id", uuidToString(task.ID), "error", err)
		return false
	}
	if asked == nil {
		return true
	}
	if comment, err := h.Queries.GetComment(ctx, asked.ID); err == nil {
		resp := commentToResponse(comment, nil, nil)
		resp.IssueRevision = asked.IssueRevision
		applyCommentSupplements(&resp, []CommentSupplementResponse{{
			TaskID: uuidToString(task.ID), AgentID: uuidToString(task.AgentID), Status: asked.SupplementStatus,
		}})
		payload := map[string]any{"comment": resp, "issue_revision": asked.IssueRevision}
		service.AddCommentIssueTouch(payload, asked.IssueUpdatedAt, asked.IssueLastActivityAt)
		h.publish(protocol.EventCommentCreated, uuidToString(member.WorkspaceID), "member", uuidToString(member.UserID), payload)
	}
	h.notifyTaskSupplementAvailable(ctx, task)
	return true
}
