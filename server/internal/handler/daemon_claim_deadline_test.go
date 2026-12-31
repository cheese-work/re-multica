package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestClaimTaskByRuntimeSetsIssueDeadline(t *testing.T) {
	ctx := context.Background()
	runtimeID := createClaimReclaimRuntime(t, ctx, "deadline runtime")
	agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "deadline agent")
	dbfx.Exec(t, "UPDATE issue SET assignee_id=$1, assignee_type='agent', priority='high' WHERE id=$2", agentID, issueID)
	for hours := 1; hours <= 8; hours++ {
		dbfx.Issue(t, "completed issue for deadline", testutil.Cols{
			"status": "done", "priority": "high", "assignee_type": "agent", "assignee_id": agentID,
			"status_changed_at": testutil.Raw("now() - interval '1 day'"),
			"first_executed_at": time.Now().Add(-24*time.Hour - time.Duration(hours)*time.Hour),
		})
	}
	createDispatchedClaimFixtureTask(t, ctx, agentID, runtimeID, issueID, "120 seconds", false)
	req := newOwnerDaemonRequest("POST", "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil)
	req = withURLParam(req, "runtimeId", runtimeID)
	var resp struct {
		Task *AgentTaskResponse `json:"task"`
	}
	testutil.Call(t, testHandler.ClaimTaskByRuntime, req).Want(http.StatusOK).JSON(&resp)
	if resp.Task == nil {
		t.Fatal("expected to receive the task")
	}
	deadline, err := time.Parse(time.RFC3339, resp.Task.IssueDueDate)
	if err != nil {
		t.Fatalf("claim deadline %q is missing an exact time", resp.Task.IssueDueDate)
	}
	if left := time.Until(deadline); left < 6*time.Hour || left > 7*time.Hour {
		t.Errorf("deadline is %s from now, want the 6.6-hour agent/priority percentile", left)
	}
	if !strings.Contains(resp.Task.IssueDeadlineBasis, "agent and priority") {
		t.Errorf("claim deadline basis %q does not identify the matching sample", resp.Task.IssueDeadlineBasis)
	}
	var hasDate bool
	dbfx.QueryRow(t, "SELECT due_date IS NOT NULL FROM issue WHERE id=$1", issueID).Scan(&hasDate)
	if !hasDate {
		t.Fatal("claim deadline was not stored on the issue")
	}
}

func TestClaimTaskByRuntimePreservesManualDueDate(t *testing.T) {
	ctx := context.Background()
	runtimeID := createClaimReclaimRuntime(t, ctx, "manual deadline runtime")
	agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "manual deadline agent")
	dbfx.Exec(t, "UPDATE issue SET assignee_id=$1, assignee_type='agent', due_date='2099-01-10' WHERE id=$2", agentID, issueID)
	dbfx.Issue(t, "completed issue for manual deadline control", testutil.Cols{
		"status": "done", "status_changed_at": testutil.Raw("now() - interval '1 day'"),
		"first_executed_at": time.Now().Add(-48 * time.Hour),
	})
	createDispatchedClaimFixtureTask(t, ctx, agentID, runtimeID, issueID, "120 seconds", false)
	req := newOwnerDaemonRequest("POST", "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil)
	req = withURLParam(req, "runtimeId", runtimeID)
	var resp struct {
		Task *AgentTaskResponse `json:"task"`
	}
	testutil.Call(t, testHandler.ClaimTaskByRuntime, req).Want(http.StatusOK).JSON(&resp)
	if resp.Task == nil || resp.Task.IssueDueDate != "2099-01-10" {
		t.Fatalf("claim did not preserve the manual due date")
	}
}

func TestAgentCannotBlockWithNoNewDeadline(t *testing.T) {
	f := newBlockedWaitFixture(t, "deadline required before blocking")
	f.addBlocker(t, "todo")
	agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, map[string]any{"status": "blocked"}).Want(http.StatusUnprocessableEntity)
	f.moveToBlocked(t, map[string]any{
		"due_date":       time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"deadline_basis": "Scheduled dependency check in one hour",
	}).Want(http.StatusOK)
}

func TestIssueDeadlineTimedWriteAndMemberProtection(t *testing.T) {
	f := newBlockedWaitFixture(t, "member deadline")
	memberDate := "2099-01-10T08:05:00+07:00"
	var issue IssueResponse
	updateIssueForTest(t, f.issueID, map[string]any{"due_date": memberDate}).Want(http.StatusOK).JSON(&issue)
	if issue.DueDate == nil || *issue.DueDate != "2099-01-10T01:05:00Z" {
		t.Fatalf("member deadline = %v, want original instant in UTC", issue.DueDate)
	}
	agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, map[string]any{
		"due_date": "2099-01-11T01:05:00Z", "deadline_basis": "scheduled retry",
	}).Want(http.StatusUnprocessableEntity)
}
