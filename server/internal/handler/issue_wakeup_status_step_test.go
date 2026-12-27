package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// A status wait fires only after the status changed, so the run it wakes must
// work on the awaited status, not on the step of the run that registered it.

type statusWait struct {
	issue, agent, runtime, awaited, next, runID string
}

// fireStatusWait has a run on in_review register a wait for the awaited status,
// lets fire make the rule due, and returns the run it woke.
func fireStatusWait(t *testing.T, input service.WakeupInput, fire func(issue, awaited, wakeupID string)) statusWait {
	t.Helper()
	runtime := dbfx.Runtime(t, "status wait")
	agent := dbfx.Agent(t, "status wait agent", runtime)
	suffix := uuid.NewString()[:8]
	awaited, next := "merged_"+suffix, "accept_"+suffix
	for i, key := range []string{awaited, next} {
		id := dbfx.Insert(t, "issue_status", testutil.Cols{"workspace_id": testWorkspaceID, "key": key, "name": key, "category": "started", "color": "#123456", "position": 90000 + i})
		dbfx.Cleanup(t, "DELETE FROM issue_status WHERE id=$1", id)
	}
	wf := createTestWorkflow(t, "Status wait "+suffix, "in_review", awaited, next)
	project := createWorkflowTestProject(t, "Status wait "+suffix)
	setProjectWorkflow(t, project, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	issue := dbfx.Issue(t, "status wait", testutil.Cols{"project_id": project, "status": "in_review", "assignee_type": "agent", "assignee_id": agent})
	dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
	dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
	source := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": runtime, "status": "completed", "workflow_step": "in_review"})

	input.AgentID, input.Kind, input.Instruction = agent, "event", "accept the merged change"
	input.Condition, _ = json.Marshal(map[string]any{"type": "issue_field", "field": "status", "value": awaited})
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	w, err := svc.Create(context.Background(), parseUUID(issue), parseUUID(testUserID), parseUUID(source), input)
	if err != nil {
		t.Fatal(err)
	}
	fire(issue, awaited, uuidToString(w.ID))
	if err := svc.TickWorkspaces(context.Background(), parseUUID(testWorkspaceID)); err != nil {
		t.Fatal(err)
	}
	var runID string
	dbfx.QueryRow(t, `SELECT id::text FROM agent_task_queue WHERE issue_id = $1 AND context->>'wakeup_id' = $2`, issue, uuidToString(w.ID)).Scan(&runID)
	return statusWait{issue: issue, agent: agent, runtime: runtime, awaited: awaited, next: next, runID: runID}
}

func (w statusWait) claim(t *testing.T) {
	t.Helper()
	if run, _, _, raw := claimAgentInstructionsForTest(t, w.runtime); run != w.runID {
		t.Fatalf("claimed %q, want status wait %q: %s", run, w.runID, raw)
	}
}

// reachAwaited moves the issue to the awaited status and makes the rule due.
func reachAwaited(t *testing.T) func(issue, awaited, wakeupID string) {
	return func(issue, awaited, wakeupID string) {
		updateIssueForTest(t, issue, map[string]any{"status": awaited}).Want(http.StatusOK)
		dbfx.Exec(t, `UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id = $1`, wakeupID)
	}
}

func TestStatusWaitRunMovesIssueOnFromAwaitedStatus(t *testing.T) {
	seedTestCatalog(t)
	setDeliveryGateForTest(t, false)
	wait := fireStatusWait(t, service.WakeupInput{}, reachAwaited(t))

	wait.claim(t)
	if got := taskWorkflowStep(t, wait.runID); got != wait.awaited {
		t.Errorf("status wait run step = %q, want the awaited %q", got, wait.awaited)
	}
	agentUpdateIssue(t, wait.issue, wait.agent, wait.runID, map[string]any{"status": wait.next}).Want(http.StatusOK)
	if status, _, _ := issueStatusAndAssignee(t, wait.issue); status != wait.next {
		t.Fatalf("status = %q, want %q", status, wait.next)
	}
}

func TestStatusWaitRunRefusedAfterIssueLeftAwaitedStatus(t *testing.T) {
	seedTestCatalog(t)
	wait := fireStatusWait(t, service.WakeupInput{}, reachAwaited(t))
	updateIssueForTest(t, wait.issue, map[string]any{"status": "blocked"}).Want(http.StatusOK)

	wait.claim(t)
	body := agentUpdateIssue(t, wait.issue, wait.agent, wait.runID, map[string]any{"status": wait.next}).Want(http.StatusConflict).Map()
	if body["code"] != "workflow_step_moved" || body["step"] != wait.awaited || body["current_status"] != "blocked" {
		t.Fatalf("refusal = %v", body)
	}
}

// A status wait that hit its deadline never saw the awaited status, so its run
// keeps the registering run's step.
func TestTimedOutStatusWaitRunKeepsRegisteringStep(t *testing.T) {
	seedTestCatalog(t)
	wait := fireStatusWait(t, service.WakeupInput{ExpiresInSeconds: 3600, OnTimeout: "wake"}, func(_, _, wakeupID string) {
		dbfx.Exec(t, `UPDATE issue_wakeup SET expires_at = now() - interval '1 second', next_fire_at = now() - interval '1 second' WHERE id = $1`, wakeupID)
	})

	wait.claim(t)
	if got := taskWorkflowStep(t, wait.runID); got != "in_review" {
		t.Fatalf("timed-out wait run step = %q, want the registering run's in_review", got)
	}
}
