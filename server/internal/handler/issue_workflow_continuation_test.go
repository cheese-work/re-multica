package handler

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestQueuedWorkflowMentionFollowsCurrentAssignee(t *testing.T) {
	seedTestCatalog(t)
	review := createTestCustomStatus(t, "agent_review", "started").Key
	project := createWorkflowTestProject(t, "Comment continuation "+workflowTestSuffix())
	wf := createTestWorkflow(t, "Comment continuation "+workflowTestSuffix(), review, "in_progress")
	setProjectWorkflow(t, project, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)

	for _, tc := range []struct {
		name        string
		nonAssignee bool
		claimFirst  bool
		retry       bool
		assignLater bool
		duringMove  bool
	}{
		{name: "assignee"},
		{name: "non-assignee", nonAssignee: true},
		{name: "already claimed", claimFirst: true},
		{name: "retry after a move", claimFirst: true, retry: true},
		{name: "new assignee", assignLater: true},
		{name: "claims during status update", duringMove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := dbfx.Runtime(t, "mention "+tc.name)
			agent := dbfx.Agent(t, "mentioned "+tc.name, runtime)
			owner := agent
			if tc.nonAssignee || tc.assignLater {
				owner = dbfx.Agent(t, "issue owner", runtime)
			}
			issue := dbfx.Issue(t, "workflow mention", testutil.Cols{
				"project_id": project, "status": review, "assignee_type": "agent", "assignee_id": owner,
			})
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), issue)
			req := withURLParam(newRequest("POST", "/api/issues/"+issue+"/comments",
				map[string]any{"content": fmt.Sprintf("[@Agent](mention://agent/%s) please fix the review findings", agent)}), "id", issue)
			testutil.Call(t, testHandler.CreateComment, req).Want(http.StatusCreated)

			var run, brief string
			claim := func() {
				t.Helper()
				var raw string
				run, _, _, raw = claimAgentInstructionsForTest(t, runtime)
				if run == "" {
					t.Fatalf("mention produced no claim: %s", raw)
				}
				brief = raw
			}
			if tc.claimFirst {
				claim()
			}
			if tc.duringMove {
				afterUnclaimedRunsReconciledHook = func(context.Context) { claim() }
				t.Cleanup(func() { afterUnclaimedRunsReconciledHook = nil })
			}
			updateIssueForTest(t, issue, map[string]any{"status": "in_progress", "suppress_run": true}).Want(http.StatusOK)
			afterUnclaimedRunsReconciledHook = nil
			if tc.assignLater {
				updateIssueForTest(t, issue, map[string]any{
					"assignee_type": "agent", "assignee_id": agent, "suppress_run": true,
				}).Want(http.StatusOK)
			}
			if !tc.claimFirst && !tc.duringMove {
				claim()
			}

			if tc.retry {
				run = claimWorkflowRetry(t, runtime, run)
			}
			result := agentUpdateIssue(t, issue, agent, run, map[string]any{"status": review})
			if tc.claimFirst || tc.nonAssignee {
				body := result.Want(http.StatusConflict).Map()
				if body["code"] != "workflow_step_moved" || body["step"] != review {
					t.Fatalf("wrong stale-step refusal: %v", body)
				}
				return
			}
			result.Want(http.StatusOK)
			if !strings.Contains(brief, `"project_workflow"`) || strings.Contains(brief, "This run remains bound to") {
				t.Errorf("claim returned a stale-step brief: %s", brief)
			}
		})
	}
}

// A timer can fire on either side of the move. The claim must use the
// current assignee's step in both cases.
func TestQueuedWorkflowWakeupFollowsCurrentAssignee(t *testing.T) {
	seedTestCatalog(t)
	project := createWorkflowTestProject(t, "Timer continuation "+workflowTestSuffix())
	wf := createTestWorkflow(t, "Timer continuation "+workflowTestSuffix(), "in_review", "in_progress")
	setProjectWorkflow(t, project, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)

	for _, tc := range []struct {
		name      string
		fireFirst bool
		retry     bool
	}{
		{name: "fires before the move", fireFirst: true},
		{name: "fires after the move"},
		{name: "retry after a move", fireFirst: true, retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := dbfx.Runtime(t, "timer "+tc.name)
			agent := dbfx.Agent(t, "timer agent "+tc.name, runtime)
			issue := dbfx.Issue(t, "workflow timer", testutil.Cols{
				"project_id": project, "status": "in_review", "assignee_type": "agent", "assignee_id": agent,
			})
			dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id = $1", issue)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), issue)
			source := dbfx.Task(t, agent, testutil.Cols{
				"issue_id": issue, "runtime_id": runtime, "status": "completed", "workflow_step": "in_review",
			})
			svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
			rule, err := svc.Create(t.Context(), parseUUID(issue), parseUUID(testUserID), parseUUID(source),
				service.WakeupInput{Kind: "at", AfterSeconds: 600, AgentID: agent, Instruction: "Continue the fix."})
			if err != nil {
				t.Fatal(err)
			}
			fire := func() {
				t.Helper()
				dbfx.Exec(t, "UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id = $1", rule.ID)
				if err := svc.TickWorkspaces(t.Context(), parseUUID(testWorkspaceID)); err != nil {
					t.Fatal(err)
				}
				var queued int
				dbfx.QueryRow(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status = 'queued' AND context->>'wakeup_id' = $2",
					issue, uuidToString(rule.ID)).Scan(&queued)
				if queued != 1 {
					t.Fatalf("timer queued %d runs, want 1", queued)
				}
			}
			if tc.fireFirst {
				fire()
			}
			var parent string
			if tc.retry {
				parent, _, _, _ = claimAgentInstructionsForTest(t, runtime)
				if parent == "" {
					t.Fatal("timer produced no claim before the move")
				}
			}
			updateIssueForTest(t, issue, map[string]any{"status": "in_progress", "suppress_run": true}).Want(http.StatusOK)
			if !tc.fireFirst {
				fire()
			}
			if tc.retry {
				run := claimWorkflowRetry(t, runtime, parent)
				body := agentUpdateIssue(t, issue, agent, run, map[string]any{"status": "in_review"}).Want(http.StatusConflict).Map()
				if body["code"] != "workflow_step_moved" || body["step"] != "in_review" {
					t.Fatalf("wrong stale-step refusal: %v", body)
				}
				return
			}
			run, _, _, raw := claimAgentInstructionsForTest(t, runtime)
			if run == "" {
				t.Fatalf("timer produced no claim: %s", raw)
			}
			agentUpdateIssue(t, issue, agent, run, map[string]any{"status": "in_review"}).Want(http.StatusOK)
		})
	}
}

// Retry the real claimed attempt through the failure path, then claim the child.
func claimWorkflowRetry(t *testing.T, runtime, parent string) string {
	t.Helper()
	parentID := parseUUID(parent)
	if _, err := testHandler.TaskService.FailTask(t.Context(), parentID, "task timed out",
		"prior-session", "", "", "timeout", false, "", ""); err != nil {
		t.Fatal(err)
	}
	retry, _, _, raw := claimAgentInstructionsForTest(t, runtime)
	if retry == "" {
		t.Fatalf("timeout produced no retry claim: %s", raw)
	}
	task, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(retry))
	if err != nil {
		t.Fatal(err)
	}
	if task.RetryOfTaskID != parentID {
		t.Fatalf("claimed %s with retry parent %s, want %s", retry, uuidToString(task.RetryOfTaskID), parent)
	}
	return retry
}
