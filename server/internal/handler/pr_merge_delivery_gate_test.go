package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// PR merge delivery gate (RC-308). With the workspace's delivery_gate on, a
// merge that moves an issue into a workflow step enters that step the way a
// manual status change does: the step's handler gets the issue and its run,
// merged waits a run registered on an earlier step stop, and a blocked issue
// starts its handler once the blockers end.

func setDeliveryGateForTest(t *testing.T, on bool) {
	t.Helper()
	var previous []byte
	dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $1 WHERE id = $2`, previous, testWorkspaceID)
	})
	dbfx.Exec(t, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) || jsonb_build_object('delivery_gate', $2::boolean) WHERE id = $1`, testWorkspaceID, on)
}

// mergeHandoffProject is a project on Default that hands in_review, the
// workspace's merge target here, to agent.
func mergeHandoffProject(t *testing.T, agent string) string {
	t.Helper()
	setWorkspacePRMergeStatusForTest(t, "in_review")
	project := createWorkflowTestProject(t, "Merge handoff "+workflowTestSuffix())
	setColumnHandoff(t, project, "in_review", handToAgent(agent, "Verify the merged change.")).Want(http.StatusOK)
	return project
}

func mergeLinkedPRs(t *testing.T, issue string) {
	t.Helper()
	linkMergedGitHubPRForTest(t, issue, "merge-gate-"+workflowTestSuffix())
	testHandler.maybeAutoCompleteIssue(context.Background(), parseUUID(testWorkspaceID), parseUUID(issue), nil)
}

func issueTasksForTest(t *testing.T, issue string) []db.AgentTaskQueue {
	t.Helper()
	tasks, err := testHandler.Queries.ListTasksByIssue(context.Background(), parseUUID(issue))
	if err != nil {
		t.Fatal(err)
	}
	return tasks
}

func TestPRMergeDeliveryGateHandsOffTargetStep(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	project := mergeHandoffProject(t, agent)

	t.Run("gate off keeps the status-only move", func(t *testing.T) {
		setDeliveryGateForTest(t, false)
		issue := dbfx.Issue(t, "merge gate off", testutil.Cols{"project_id": project, "status": "in_progress"})
		mergeLinkedPRs(t, issue)
		status, assigneeType, _ := issueStatusAndAssignee(t, issue)
		if status != "in_review" || assigneeType != "" {
			t.Fatalf("status/assignee = %s/%s, want in_review and unassigned", status, assigneeType)
		}
		if n := len(issueTasksForTest(t, issue)); n != 0 {
			t.Fatalf("gate off queued %d runs", n)
		}
	})

	t.Run("gate on enters the step", func(t *testing.T) {
		setDeliveryGateForTest(t, true)
		issue := dbfx.Issue(t, "merge gate on", testutil.Cols{"project_id": project, "status": "in_progress"})
		mergeLinkedPRs(t, issue)
		status, assigneeType, assigneeID := issueStatusAndAssignee(t, issue)
		if status != "in_review" || assigneeType != "agent" || assigneeID != agent {
			t.Fatalf("status/assignee = %s/%s/%s, want in_review handed to %s", status, assigneeType, assigneeID, agent)
		}
		tasks := issueTasksForTest(t, issue)
		if len(tasks) != 1 || tasks[0].WorkflowStep.String != "in_review" {
			t.Fatalf("tasks = %+v, want one run on in_review", tasks)
		}
		if brief := claimBriefForTest(t, issue, tasks[0]); !strings.Contains(brief, "Verify the merged change.") {
			t.Fatalf("run is missing the step brief:\n%s", brief)
		}
	})

	t.Run("gate on without a handler is a status-only move", func(t *testing.T) {
		setDeliveryGateForTest(t, true)
		// Default hands in_review off in this test, so use a named workflow.
		plain := createWorkflowTestProject(t, "Merge no handoff "+workflowTestSuffix())
		setProjectWorkflow(t, plain, map[string]any{"workflow_id": createTestWorkflow(t, "Merge plain "+workflowTestSuffix(), "in_progress", "in_review").ID}).Want(http.StatusOK)
		issue := dbfx.Issue(t, "merge gate no handler", testutil.Cols{"project_id": plain, "status": "in_progress"})
		mergeLinkedPRs(t, issue)
		if status, assigneeType, _ := issueStatusAndAssignee(t, issue); status != "in_review" || assigneeType != "" {
			t.Fatalf("status/assignee = %s/%s, want in_review and unassigned", status, assigneeType)
		}
		if n := len(issueTasksForTest(t, issue)); n != 0 {
			t.Fatalf("no handler queued %d runs", n)
		}
	})
}

// mergedWaitForTest registers a pull_request merged wait the way a run does
// (source = that run) and returns it.
func mergedWaitForTest(t *testing.T, issue, agent string, source pgtype.UUID) db.IssueWakeup {
	t.Helper()
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	w, err := svc.Create(context.Background(), parseUUID(issue), parseUUID(testUserID), source, service.WakeupInput{
		AgentID: agent, Kind: "event", Instruction: "verify the merge",
		Condition: json.RawMessage(`{"type":"pull_request","event":"merged"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestPRMergeDeliveryGateSupersedesStaleMergedWaits(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	project := mergeHandoffProject(t, agent)
	setDeliveryGateForTest(t, true)
	issue := dbfx.Issue(t, "merge supersedes waits", testutil.Cols{"project_id": project, "status": "in_progress"})
	dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
	dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)

	// A run on in_progress registered the wait, so its run would be bound to
	// in_progress after the merge moved the issue on.
	earlier := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": testRuntimeID, "status": "completed", "workflow_step": "in_progress"})
	stale := mergedWaitForTest(t, issue, agent, parseUUID(earlier))
	staleRun := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": testRuntimeID, "workflow_step": "in_progress",
		"context": `{"wakeup_id":"` + uuidToString(stale.ID) + `"}`})
	// A run already on the target step registered this one; it stays.
	current := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": testRuntimeID, "status": "completed", "workflow_step": "in_review"})
	kept := mergedWaitForTest(t, issue, agent, parseUUID(current))

	mergeLinkedPRs(t, issue)

	var enabled bool
	var lastError *string
	dbfx.QueryRow(t, `SELECT enabled, last_error FROM issue_wakeup WHERE id = $1`, stale.ID).Scan(&enabled, &lastError)
	if enabled || lastError == nil || *lastError != "superseded_by_merge" {
		t.Fatalf("stale merged wait enabled=%v last_error=%v, want disabled as superseded_by_merge", enabled, lastError)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM issue_wakeup WHERE id = $1 AND disabled_at IS NOT NULL`, stale.ID); n != 1 {
		t.Fatal("stale merged wait can still have its runs claimed")
	}
	var runStatus string
	dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id = $1`, staleRun).Scan(&runStatus)
	if runStatus != "cancelled" {
		t.Fatalf("stale wait's unstarted run = %s, want cancelled", runStatus)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM issue_wakeup WHERE id = $1 AND enabled`, kept.ID); n != 1 {
		t.Fatal("a merged wait registered on the target step was stopped")
	}
}

func TestPRMergeDeliveryGateStartsBlockedHandlerWhenBlockersEnd(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	project := mergeHandoffProject(t, agent)
	setDeliveryGateForTest(t, true)
	prerequisite := blockerTestIssue(t, map[string]any{"status": "todo"})
	issue := blockerTestIssue(t, map[string]any{"status": "in_progress", "project_id": project, "blocked_by": []string{prerequisite.ID}})

	mergeLinkedPRs(t, issue.ID)
	if status, _, assigneeID := issueStatusAndAssignee(t, issue.ID); status != "in_review" || assigneeID != agent {
		t.Fatalf("status/assignee = %s/%s, want in_review handed to %s", status, assigneeID, agent)
	}
	if n := len(issueTasksForTest(t, issue.ID)); n != 0 {
		t.Fatalf("blocked handoff queued %d runs", n)
	}

	updateIssueForTest(t, prerequisite.ID, map[string]any{"status": "done"}).Want(http.StatusOK)
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	if err := svc.TickWorkspaces(context.Background(), parseUUID(testWorkspaceID)); err != nil {
		t.Fatal(err)
	}
	tasks := issueTasksForTest(t, issue.ID)
	if len(tasks) != 1 || tasks[0].AgentID != parseUUID(agent) || tasks[0].WorkflowStep.String != "in_review" {
		t.Fatalf("tasks after blockers ended = %+v, want one in_review run for the handler", tasks)
	}
}

func TestIssueWriteReportsBlockedHandoff(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	project := mergeHandoffProject(t, agent)
	prerequisite := blockerTestIssue(t, map[string]any{"status": "todo"})
	issue := blockerTestIssue(t, map[string]any{"status": "in_progress", "project_id": project, "blocked_by": []string{prerequisite.ID}})

	var resp IssueResponse
	updateIssueForTest(t, issue.ID, map[string]any{"status": "in_review"}).Want(http.StatusOK).JSON(&resp)
	if resp.RunOutcome == nil || resp.RunOutcome.ReasonCode != ReasonBlockedByIssues || resp.RunOutcome.Status != DispatchDeferred {
		t.Fatalf("run_outcome = %+v, want deferred for %s", resp.RunOutcome, ReasonBlockedByIssues)
	}
}

// Without a handler on the target step nobody else is woken by the merge, so
// the earlier step's merged wait is the issue's only follow-up and stays.
// Disabling it would park the issue silently at the target (RC-308 review).
func TestPRMergeDeliveryGateKeepsMergedWaitWithoutHandler(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	setWorkspacePRMergeStatusForTest(t, "in_review")
	setDeliveryGateForTest(t, true)
	plain := createWorkflowTestProject(t, "Merge wait no handoff "+workflowTestSuffix())
	setProjectWorkflow(t, plain, map[string]any{"workflow_id": createTestWorkflow(t, "Merge wait plain "+workflowTestSuffix(), "in_progress", "in_review").ID}).Want(http.StatusOK)
	issue := dbfx.Issue(t, "merge keeps only wait", testutil.Cols{"project_id": plain, "status": "in_progress"})
	dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
	dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
	earlier := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": testRuntimeID, "status": "completed", "workflow_step": "in_progress"})
	wait := mergedWaitForTest(t, issue, agent, parseUUID(earlier))

	mergeLinkedPRs(t, issue)

	if status, assigneeType, _ := issueStatusAndAssignee(t, issue); status != "in_review" || assigneeType != "" {
		t.Fatalf("status/assignee = %s/%s, want a status-only move to in_review", status, assigneeType)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM issue_wakeup WHERE id = $1 AND enabled AND disabled_at IS NULL AND last_error IS DISTINCT FROM 'superseded_by_merge'`, wait.ID); n != 1 {
		t.Fatal("the only merged wait was stopped although no handler took the issue")
	}
}
