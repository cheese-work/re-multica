package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// activeTaskStatuses are the non-terminal states CancelAgentTasksByIssue sweeps
// (server/pkg/db/queries/agent.sql). An explicit keep must preserve them all.
var activeTaskStatuses = []string{"queued", "dispatched", "running", "waiting_local_directory", "deferred"}

// insertIssueTaskWithStatus inserts one active task for the agent on the issue
// in the given status, populating the per-status columns the schema expects
// (started_at for running, fire_at for deferred, wait_reason for
// waiting_local_directory), and registers cleanup.
func insertIssueTaskWithStatus(t *testing.T, agentID, issueID, status string) string {
	t.Helper()
	var startedAt, fireAt, waitReason any // nil => SQL NULL
	switch status {
	case "running":
		startedAt = time.Now()
	case "deferred":
		fireAt = time.Now().Add(time.Hour)
	case "waiting_local_directory":
		waitReason = "waiting for local directory"
	}
	var taskID string
	if err := testPool.QueryRow(context.Background(), `
		INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, issue_id, started_at, fire_at, wait_reason)
		VALUES ($1, (SELECT runtime_id FROM agent WHERE id = $1), $2, 0, $3, $4, $5, $6)
		RETURNING id
	`, agentID, status, issueID, startedAt, fireAt, waitReason).Scan(&taskID); err != nil {
		t.Fatalf("insert %s task: %v", status, err)
	}
	t.Cleanup(func() { testPool.Exec(context.Background(), testutil.DeleteTaskByID, taskID) })
	return taskID
}

// TestUpdateIssueCancelStatusDoesNotCancelActiveTasks covers explicit keep,
// including mention-triggered runs from other agents.
func TestUpdateIssueCancelStatusDoesNotCancelActiveTasks(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}

	ownerAgent := createHandlerTestAgent(t, "CancelStatusNoCancelOwner", []byte("[]"))
	mentionAgent := createHandlerTestAgent(t, "CancelStatusNoCancelMention", []byte("[]"))

	for i, status := range activeTaskStatuses {
		t.Run(status, func(t *testing.T) {
			issueID := insertAgentAssignedIssue(t, ownerAgent, 92130+i, "cancel-status-no-cancel-"+status)
			ownerTask := insertIssueTaskWithStatus(t, ownerAgent, issueID, status)
			mentionTask := insertRunningIssueTask(t, mentionAgent, issueID)

			w := httptest.NewRecorder()
			req := newRequest("PUT", "/api/issues/"+issueID, map[string]any{
				"status":      "cancelled",
				"cancel_runs": "keep",
			})
			req = withURLParam(req, "id", issueID)
			testHandler.UpdateIssue(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("UpdateIssue cancel: expected 200, got %d: %s", w.Code, w.Body.String())
			}

			if got := taskStatus(t, ownerTask); got != status {
				t.Fatalf("assignee's %s task must survive issue → cancelled, got status %q", status, got)
			}
			if got := taskStatus(t, mentionTask); got != "running" {
				t.Fatalf("unrelated agent's task must survive issue → cancelled, got status %q", got)
			}
		})
	}
}

// TestBatchUpdateIssueCancelStatusDoesNotCancelActiveTasks is the batch-path
// mirror — BatchUpdateIssues shares the same no-cancel-on-cancelled behavior.
// One issue per active state is cancelled in a single batch call; every task
// must keep its original status.
func TestBatchUpdateIssueCancelStatusDoesNotCancelActiveTasks(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}

	ownerAgent := createHandlerTestAgent(t, "BatchCancelStatusNoCancelOwner", []byte("[]"))

	issueIDs := make([]string, 0, len(activeTaskStatuses))
	taskByStatus := make(map[string]string, len(activeTaskStatuses))
	for i, status := range activeTaskStatuses {
		issueID := insertAgentAssignedIssue(t, ownerAgent, 92140+i, "batch-cancel-status-no-cancel-"+status)
		taskByStatus[status] = insertIssueTaskWithStatus(t, ownerAgent, issueID, status)
		issueIDs = append(issueIDs, issueID)
	}

	w := httptest.NewRecorder()
	req := newRequest("POST", "/api/issues/batch-update", map[string]any{
		"issue_ids": issueIDs,
		"updates": map[string]any{
			"status":      "cancelled",
			"cancel_runs": "keep",
		},
	})
	testHandler.BatchUpdateIssues(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("BatchUpdateIssues cancel: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	for status, taskID := range taskByStatus {
		if got := taskStatus(t, taskID); got != status {
			t.Fatalf("%s task must survive batch issue → cancelled, got status %q", status, got)
		}
	}
}

func TestCancelIssueRequiresRunAction(t *testing.T) {
	agent := createHandlerTestAgent(t, "CancelIssueRunAction", []byte("[]"))
	issueID := insertAgentAssignedIssue(t, agent, 92150, "cancel-run-action")
	callerID := insertIssueTaskWithStatus(t, agent, issueID, "running")
	otherID := insertIssueTaskWithStatus(t, agent, issueID, "queued")

	req := withURLParam(newRequest("PUT", "/api/issues/"+issueID, map[string]any{
		"status": "cancelled",
	}), "id", issueID)
	req.Header.Set("X-Agent-ID", agent)
	req.Header.Set("X-Task-ID", callerID)
	w := httptest.NewRecorder()
	testHandler.UpdateIssue(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), otherID) ||
		strings.Contains(w.Body.String(), callerID) {
		t.Fatalf("expected 409 identifying only the other run, got %d: %s", w.Code, w.Body)
	}
}

func TestCancelIssueStopRuns(t *testing.T) {
	agent := createHandlerTestAgent(t, "StopIssueRuns", []byte("[]"))
	for i, batch := range []bool{false, true} {
		issueID := insertAgentAssignedIssue(t, agent, 92151+i, "stop-issue-runs")
		callerID := insertIssueTaskWithStatus(t, agent, issueID, "running")
		running := insertIssueTaskWithStatus(t, agent, issueID, "running")
		queued := insertIssueTaskWithStatus(t, agent, issueID, "queued")

		send := func(action string, dryRun bool) *httptest.ResponseRecorder {
			patch := map[string]any{"status": "cancelled", "cancel_runs": action}
			req := withURLParam(newRequest("PUT", "/api/issues/"+issueID, patch), "id", issueID)
			handle := testHandler.UpdateIssue
			if batch {
				req = newRequest("POST", "/api/issues/batch-update", map[string]any{
					"issue_ids": []string{issueID}, "updates": patch, "dry_run": dryRun,
					"labels": map[string]any{"clear": true},
				})
				handle = testHandler.BatchUpdateIssues
			}
			req.Header.Set("X-Agent-ID", agent)
			req.Header.Set("X-Task-ID", callerID)
			w := httptest.NewRecorder()
			handle(w, req)
			return w
		}
		if batch {
			preview := send("", true)
			if !strings.Contains(preview.Body.String(), issueCancelRunsCode) {
				t.Fatalf("batch dry run did not identify the required choice: %s", preview.Body)
			}
		}
		w := send("", false)
		if !strings.Contains(w.Body.String(), issueCancelRunsCode) ||
			!strings.Contains(w.Body.String(), queued) || !strings.Contains(w.Body.String(), running) ||
			strings.Contains(w.Body.String(), callerID) {
			t.Fatalf("batch=%t: expected refusal with both peer IDs, got %d: %s", batch, w.Code, w.Body)
		}
		var status string
		dbfx.QueryRow(t, "SELECT status FROM issue WHERE id = $1", issueID).Scan(&status)
		if status != "todo" || taskStatus(t, queued) != "queued" || taskStatus(t, running) != "running" {
			t.Fatalf("batch=%t: refusal changed the issue or its runs", batch)
		}

		w = send("stop", false)
		if w.Code != http.StatusOK {
			t.Fatalf("batch=%t: expected 200, got %d: %s", batch, w.Code, w.Body)
		}
		dbfx.QueryRow(t, "SELECT status FROM issue WHERE id = $1", issueID).Scan(&status)
		if status != "cancelled" || taskStatus(t, queued) != "cancelled" ||
			taskStatus(t, running) != "cancelled" || taskStatus(t, callerID) != "running" {
			t.Fatalf("batch=%t: stop should close the issue and stop both peer runs while the caller survives: %s", batch, w.Body)
		}
	}
}

func TestCancelIssueWithOnlyCallerRun(t *testing.T) {
	agent := createHandlerTestAgent(t, "SelfCancelIssue", []byte("[]"))
	issueID := insertAgentAssignedIssue(t, agent, 92153, "cancel-with-only-caller")
	callerID := insertIssueTaskWithStatus(t, agent, issueID, "running")
	req := withURLParam(newRequest("PUT", "/api/issues/"+issueID, map[string]any{
		"status": "cancelled", "description": "Closing this issue",
	}), "id", issueID)
	req.Header.Set("X-Agent-ID", agent)
	req.Header.Set("X-Task-ID", callerID)
	w := httptest.NewRecorder()
	testHandler.UpdateIssue(w, req)
	if w.Code != http.StatusOK || taskStatus(t, callerID) != "running" {
		t.Fatalf("expected caller to close the issue without stopping itself, got %d: %s", w.Code, w.Body)
	}
}
