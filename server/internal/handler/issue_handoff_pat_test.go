package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestPATWorkflowHandoffRefusalRollsBack(t *testing.T) {
	seedTestCatalog(t)
	agentID := seededReadyAgentID(t)
	projectID := createWorkflowTestProject(t, "PAT handoff project")
	setColumnHandoff(t, projectID, "in_progress", map[string]any{"handler": map[string]any{"type": "member", "id": testUserID}}).Want(http.StatusOK)
	token := newCancelTestPAT(t)
	var runtimeID string
	dbfx.QueryRow(t, `SELECT runtime_id::text FROM agent WHERE id = $1`, agentID).Scan(&runtimeID)
	for i := range 5 {
		issueID := dbfx.Issue(t, "PAT handoff", testutil.Cols{
			"project_id": projectID, "status": "in_review", "assignee_type": "agent", "assignee_id": agentID,
		})
		taskID := dbfx.Task(t, agentID, testutil.Cols{
			"issue_id": issueID, "runtime_id": runtimeID, "status": "running", "started_at": time.Now(),
		})
		req := withURLParam(newRequest("PUT", "/api/issues/"+issueID, map[string]any{
			"status": "in_progress", "stop_previous_assignee_runs": true,
		}), "id", issueID)
		if i < 4 {
			req = cancelWithPAT(req, token)
		}
		wantCode, wantStatus, wantAssignee, wantTask := http.StatusOK, "in_progress", testUserID, "cancelled"
		if i == 3 {
			wantCode, wantStatus, wantAssignee, wantTask = http.StatusTooManyRequests, "in_review", agentID, "running"
		}
		testutil.Call(t, testHandler.UpdateIssue, req).Want(wantCode)
		status, _, assignee := issueStatusAndAssignee(t, issueID)
		var taskStatus string
		dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id = $1`, taskID).Scan(&taskStatus)
		if status != wantStatus || assignee != wantAssignee || taskStatus != wantTask {
			t.Fatalf("handoff %d: status=%s assignee=%s task=%s, want %s %s %s", i+1, status, assignee, taskStatus, wantStatus, wantAssignee, wantTask)
		}
	}
}
