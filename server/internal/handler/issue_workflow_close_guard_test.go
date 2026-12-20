package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// remapGuardIssue is closeGuardIssue (#1 and #2 close it, #3 names it, #4 is
// a closing draft) moved into projectID, with an enabled wakeup and a queued
// run that a move into Done would end.
func remapGuardIssue(t *testing.T, title string, inst int64, projectID, agentID string) (IssueResponse, remapGuardSide) {
	t.Helper()
	issue := closeGuardIssue(t, title, inst)
	dbfx.Exec(t, `UPDATE issue SET project_id = $1 WHERE id = $2`, projectID, issue.ID)
	return issue, remapSideEffects(t, issue.ID, agentID)
}

type remapGuardSide struct {
	issueID, wakeupID, taskID string
}

func remapSideEffects(t *testing.T, issueID, agentID string) remapGuardSide {
	t.Helper()
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	wakeup, err := svc.Create(context.Background(), parseUUID(issueID), parseUUID(testUserID), pgtype.UUID{},
		service.WakeupInput{AgentID: agentID, Kind: "at", AfterSeconds: 600, Instruction: "check the PR"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM issue_wakeup WHERE issue_id = $1`, issueID) })
	var runtimeID string
	dbfx.QueryRow(t, `SELECT runtime_id::text FROM agent WHERE id = $1`, agentID).Scan(&runtimeID)
	task := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id": issueID, "runtime_id": runtimeID, "status": "queued",
		"context": testutil.Raw("jsonb_build_object('wakeup_id', '" + uuidToString(wakeup.ID) + "')"),
	})
	return remapGuardSide{issueID: issueID, wakeupID: uuidToString(wakeup.ID), taskID: task}
}

// wantUntouched checks an issue kept its status, revision, wakeup and run.
func (s remapGuardSide) wantUntouched(t *testing.T, status string, revision int64) {
	t.Helper()
	var gotStatus, taskStatus string
	var gotRevision int64
	var enabled bool
	dbfx.QueryRow(t, `SELECT status, revision FROM issue WHERE id = $1`, s.issueID).Scan(&gotStatus, &gotRevision)
	dbfx.QueryRow(t, `SELECT enabled FROM issue_wakeup WHERE id = $1`, s.wakeupID).Scan(&enabled)
	dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id = $1`, s.taskID).Scan(&taskStatus)
	if gotStatus != status || gotRevision != revision || !enabled || taskStatus != "queued" {
		t.Fatalf("issue %s: status %s rev %d wakeup %v run %s, want %s rev %d with wakeup and queued run",
			s.issueID, gotStatus, gotRevision, enabled, taskStatus, status, revision)
	}
}

func (s remapGuardSide) revision(t *testing.T) int64 {
	t.Helper()
	var rev int64
	dbfx.QueryRow(t, `SELECT revision FROM issue WHERE id = $1`, s.issueID).Scan(&rev)
	return rev
}

// wantRemapRefused checks a remap was refused with 422 and that the refusal
// names no issue, PR or count.
func wantRemapRefused(t *testing.T, resp *testutil.Response, issue IssueResponse) {
	t.Helper()
	resp.Want(http.StatusUnprocessableEntity)
	body := resp.Body.String()
	for _, leak := range []string{issue.ID, issue.Identifier, "github.com", "acme/widget", `"pull_requests":`, "count", "#1", "#2"} {
		if strings.Contains(body, leak) {
			t.Fatalf("refusal discloses %q: %s", leak, body)
		}
	}
	if !strings.Contains(body, `"code":"open_pull_requests"`) {
		t.Fatalf("refusal code missing: %s", body)
	}
}

func projectWorkflowColumn(t *testing.T, projectID string) string {
	t.Helper()
	var id *string
	dbfx.QueryRow(t, `SELECT workflow_id::text FROM project WHERE id = $1`, projectID).Scan(&id)
	if id == nil {
		return ""
	}
	return *id
}

// A project switch that maps a guarded issue into Done is refused as a whole:
// the project keeps its workflow and every issue its status, wakeup and run,
// including one mapped to a status outside Done. Merging one of two closing PRs
// is not enough; after both merge the same switch succeeds.
func TestRemapGuard_ProjectSwitchRefusedUntilBothMerge(t *testing.T) {
	seedTestCatalog(t)
	resetDefaultWorkflow(t)
	const inst int64 = 8797101
	agentID := seededReadyAgentID(t)
	projectID := createWorkflowTestProject(t, "Remap guard switch project")
	guarded, gSide := remapGuardIssue(t, "remap guard switch", inst, projectID, agentID)
	other := dbfx.Issue(t, "mapped outside done", testutil.Cols{"project_id": projectID, "status": "in_review"})
	oSide := remapSideEffects(t, other, agentID)
	gRev, oRev := gSide.revision(t), oSide.revision(t)

	wf := createTestWorkflow(t, "Remap guard "+workflowTestSuffix())
	mapping := map[string]any{"workflow_id": wf.ID, "status_mapping": map[string]string{"in_progress": "done", "in_review": "todo"}}

	wantRemapRefused(t, setProjectWorkflow(t, projectID, mapping), guarded)
	if got := projectWorkflowColumn(t, projectID); got != "" {
		t.Fatalf("project switched to %s after refusal", got)
	}
	gSide.wantUntouched(t, "in_progress", gRev)
	oSide.wantUntouched(t, "in_review", oRev)
	if n := waiverCountForTest(t, guarded.ID); n != 0 {
		t.Fatalf("a remap recorded %d waivers", n)
	}

	fireCloseGuardPR(t, inst, 1, "Closes "+guarded.Identifier, "", "merged", "main")
	wantRemapRefused(t, setProjectWorkflow(t, projectID, mapping), guarded)
	gSide.wantUntouched(t, "in_progress", gSide.revision(t))
	oSide.wantUntouched(t, "in_review", oRev)

	fireCloseGuardPR(t, inst, 2, "Fix filters", "Fixes "+guarded.Identifier, "merged", "main")
	setProjectWorkflow(t, projectID, mapping).Want(http.StatusOK)
	if got := projectWorkflowColumn(t, projectID); got != wf.ID {
		t.Fatalf("project workflow = %q, want %s", got, wf.ID)
	}
	if got := issueStatusForTest(t, guarded.ID); got != "done" {
		t.Fatalf("guarded issue = %s, want done once both PRs merged", got)
	}
	if got := issueStatusForTest(t, other); got != "todo" {
		t.Fatalf("other issue = %s, want todo", got)
	}
}

// Moves outside Done, and Done for an issue whose open links only name it or
// are drafts, pass as before.
func TestRemapGuard_NonDoneAndReferenceOnlyPass(t *testing.T) {
	seedTestCatalog(t)
	resetDefaultWorkflow(t)
	const inst int64 = 8797102
	agentID := seededReadyAgentID(t)

	projectID := createWorkflowTestProject(t, "Remap guard non-done project")
	guarded, _ := remapGuardIssue(t, "remap guard non-done", inst, projectID, agentID)
	wf := createTestWorkflow(t, "Remap guard non-done "+workflowTestSuffix(), "in_review")
	setProjectWorkflow(t, projectID, map[string]any{
		"workflow_id": wf.ID, "status_mapping": map[string]string{"in_progress": "in_review"},
	}).Want(http.StatusOK)
	if got := issueStatusForTest(t, guarded.ID); got != "in_review" {
		t.Fatalf("guarded issue = %s, want in_review", got)
	}

	// Edit the closing keyword out of #1 and close #2 unmerged: only a
	// reference and a draft stay open.
	fireCloseGuardPR(t, inst, 1, "Follow-up for "+guarded.Identifier, "", "open", "main")
	fireCloseGuardPR(t, inst, 2, "Fix filters", "Fixes "+guarded.Identifier, "closed", "main")
	wf2 := createTestWorkflow(t, "Remap guard ref "+workflowTestSuffix())
	setProjectWorkflow(t, projectID, map[string]any{
		"workflow_id": wf2.ID, "status_mapping": map[string]string{"in_review": "done"},
	}).Want(http.StatusOK)
	if got := issueStatusForTest(t, guarded.ID); got != "done" {
		t.Fatalf("guarded issue = %s, want done with only a reference and a draft open", got)
	}
}

// Editing a workflow two projects share is refused as a whole when it would
// move a guarded issue of either project into Done: the workflow keeps its
// steps and the other project's issues stay where they are.
func TestRemapGuard_SharedWorkflowEditRefused(t *testing.T) {
	seedTestCatalog(t)
	resetDefaultWorkflow(t)
	const inst int64 = 8797103
	agentID := seededReadyAgentID(t)
	wf := createTestWorkflow(t, "Remap guard shared "+workflowTestSuffix(), "in_progress", "in_review")
	projectA := createWorkflowTestProject(t, "Remap guard shared A")
	projectB := createWorkflowTestProject(t, "Remap guard shared B")
	for _, p := range []string{projectA, projectB} {
		setProjectWorkflow(t, p, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	}
	plain := dbfx.Issue(t, "shared plain", testutil.Cols{"project_id": projectA, "status": "in_progress"})
	pSide := remapSideEffects(t, plain, agentID)
	moved := dbfx.Issue(t, "shared mapped outside done", testutil.Cols{"project_id": projectA, "status": "in_review"})
	mSide := remapSideEffects(t, moved, agentID)
	guarded, gSide := remapGuardIssue(t, "remap guard shared", inst, projectB, agentID)
	pRev, mRev, gRev := pSide.revision(t), mSide.revision(t), gSide.revision(t)

	edit := func(mapping map[string]string) *testutil.Response {
		body := map[string]any{"steps": statusSteps("backlog", "blocked"), "status_mapping": mapping}
		req := withURLParam(workflowRequest("PATCH", "/api/issue-workflows/"+wf.ID, body), "id", wf.ID)
		return testutil.Call(t, testHandler.UpdateIssueWorkflow, req)
	}
	wantRemapRefused(t, edit(map[string]string{"in_progress": "done", "in_review": "todo"}), guarded)

	var steps string
	dbfx.QueryRow(t, `SELECT steps::text FROM issue_workflow WHERE id = $1`, wf.ID).Scan(&steps)
	if !strings.Contains(steps, `"in_progress"`) || !strings.Contains(steps, `"in_review"`) {
		t.Fatalf("workflow steps changed after refusal: %s", steps)
	}
	for _, p := range []string{projectA, projectB} {
		if got := projectWorkflowColumn(t, p); got != wf.ID {
			t.Fatalf("project %s workflow = %q after refusal", p, got)
		}
	}
	pSide.wantUntouched(t, "in_progress", pRev)
	mSide.wantUntouched(t, "in_review", mRev)
	gSide.wantUntouched(t, "in_progress", gRev)

	// Mapping the guarded status outside Done passes.
	edit(map[string]string{"in_progress": "todo", "in_review": "todo"}).Want(http.StatusOK)
	for _, id := range []string{plain, moved, guarded.ID} {
		if got := issueStatusForTest(t, id); got != "todo" {
			t.Fatalf("issue %s = %s, want todo", id, got)
		}
	}
}

// A workflow owner who cannot see a private project using the workflow gets
// the same refusal, which names nothing from that project.
func TestRemapGuard_PrivateProjectRefusalDisclosesNothing(t *testing.T) {
	seedTestCatalog(t)
	resetDefaultWorkflow(t)
	const inst int64 = 8797104
	agentID := seededReadyAgentID(t)
	_, asOwner := addWorkflowTestMember(t, "remap-owner")
	var wf IssueWorkflowResponse
	testutil.Call(t, testHandler.CreateIssueWorkflow, asOwner(workflowRequest("POST", "/api/issue-workflows", map[string]any{
		"name": "Remap guard private " + workflowTestSuffix(), "steps": statusSteps("backlog", "in_progress", "blocked"),
	}))).Want(http.StatusCreated).JSON(&wf)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE project SET workflow_id = NULL WHERE workflow_id = $1`, wf.ID)
		testPool.Exec(context.Background(), `DELETE FROM issue_workflow WHERE id = $1`, wf.ID)
	})
	secret := dbfx.Project(t, "Remap guard secret project", testutil.Cols{"visibility": projectaccess.VisibilityPrivate})
	addProjectMemberRow(t, secret, testUserID)
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM issue WHERE project_id = $1`, secret) })
	setProjectWorkflow(t, secret, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	guarded, gSide := remapGuardIssue(t, "remap guard secret issue", inst, secret, agentID)
	gRev := gSide.revision(t)

	body := map[string]any{"steps": statusSteps("backlog", "blocked"), "status_mapping": map[string]string{"in_progress": "done"}}
	req := withURLParam(asOwner(workflowRequest("PATCH", "/api/issue-workflows/"+wf.ID, body)), "id", wf.ID)
	resp := testutil.Call(t, testHandler.UpdateIssueWorkflow, req)
	wantRemapRefused(t, resp, guarded)
	if strings.Contains(resp.Body.String(), secret) || strings.Contains(resp.Body.String(), "secret") {
		t.Fatalf("refusal discloses the private project: %s", resp.Body.String())
	}
	gSide.wantUntouched(t, "in_progress", gRev)
}
