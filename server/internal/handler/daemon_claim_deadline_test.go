package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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
	if resp.Task == nil || resp.Task.IssueDueDate != "2099-01-10" || !resp.Task.IssueDueDateLocked {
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

func TestIssueDeadlineCreateProvenance(t *testing.T) {
	f := newBlockedWaitFixture(t, "deadline creator")
	for _, tc := range []struct {
		name, date         string
		agent, quickCreate bool
		want               int
	}{
		{"agent calendar date", "2099-01-10", true, false, http.StatusOK},
		{"agent timestamp", "2099-01-10T08:05:00Z", true, false, http.StatusOK},
		{"member calendar date", "2099-01-10", false, false, http.StatusUnprocessableEntity},
		{"member timestamp", "2099-01-10T08:05:00Z", false, false, http.StatusUnprocessableEntity},
		{"member date from quick create", "2099-01-10", true, true, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"title": tc.name, "due_date": tc.date, "project_id": nil}
			if tc.quickCreate {
				dbfx.Exec(t, `UPDATE agent_task_queue SET context=jsonb_build_object(
					'type','quick_create','workspace_id',$2::text,'due_date',$3::text) WHERE id=$1`,
					f.taskID, testWorkspaceID, tc.date)
				body["origin_type"], body["origin_id"] = "quick_create", f.taskID
			}
			req := newRequest("POST", "/api/issues?workspace_id="+testWorkspaceID, body)
			if tc.agent {
				req.Header.Set("X-Actor-Source", "task_token")
				req.Header.Set("X-Agent-ID", f.agentID)
				req.Header.Set("X-Task-ID", f.taskID)
			}
			var created CreateIssueResponse
			testutil.Call(t, testHandler.CreateIssue, req).Want(http.StatusCreated).JSON(&created)
			agentUpdateIssue(t, created.ID, f.agentID, f.taskID, map[string]any{
				"due_date": "2099-01-11T01:05:00Z", "deadline_basis": "scheduled retry",
			}).Want(tc.want)
		})
	}
}

func TestIssueDeadlineResumesForReturningAgent(t *testing.T) {
	f := newBlockedWaitFixture(t, "returning deadline owner")
	workspace := parseUUID(testWorkspaceID)
	issueID := parseUUID(f.issueID)
	dbfx.Exec(t, "UPDATE issue SET assignee_type='agent',assignee_id=$2 WHERE id=$1", issueID, f.agentID)
	updateIssueForTest(t, f.issueID, map[string]any{"due_date": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}).
		Want(http.StatusOK)
	dbfx.Exec(t, "UPDATE issue SET assignee_type='member',assignee_id=$2 WHERE id=$1", issueID, testUserID)

	ctx := t.Context()
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	if err := svc.TickWorkspaces(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	const countRuns = `SELECT count(*) FROM agent_task_queue t JOIN issue_deadline d
		ON t.issue_id=d.issue_id AND t.context->>'wakeup_id'=d.wakeup_id::text WHERE d.issue_id=$1`
	if n := dbfx.Count(t, countRuns, issueID); n != 0 {
		t.Fatalf("got %d deadline runs while the issue was assigned to a person", n)
	}
	dbfx.Exec(t, "UPDATE issue SET assignee_type='agent',assignee_id=$2 WHERE id=$1", issueID, f.agentID)
	issue, err := testHandler.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: issueID, WorkspaceID: workspace})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		testHandler.armClaimIssueDeadline(ctx, issue, parseUUID(testUserID))
		if err := svc.TickWorkspaces(ctx, workspace); err != nil {
			t.Fatal(err)
		}
	}
	if n := dbfx.Count(t, countRuns, issueID); n != 1 {
		t.Fatalf("got %d deadline runs after the agent returned, want 1", n)
	}
}
