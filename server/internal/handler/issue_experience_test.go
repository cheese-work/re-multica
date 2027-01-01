package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/experiencecard"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func enableExperienceCloseGate(t *testing.T) {
	t.Helper()
	seedTestCatalog(t)
	var previous []byte
	dbfx.QueryRow(t, "SELECT settings FROM workspace WHERE id=$1", testWorkspaceID).Scan(&previous)
	dbfx.Cleanup(t, "UPDATE workspace SET settings=$2 WHERE id=$1", testWorkspaceID, previous)
	dbfx.Exec(t, "UPDATE workspace SET settings=COALESCE(settings,'{}') || '{\"experience_close_gate\":true}' WHERE id=$1", testWorkspaceID)

}

func TestExperienceCloseGate(t *testing.T) {
	enableExperienceCloseGate(t)

	f := newBlockedWaitFixture(t, "experience close gate")
	update := map[string]any{"status": "done"}
	response := agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, update).
		Want(http.StatusUnprocessableEntity).Map()
	if response["code"] != experienceCardRequiredCode || response["example"] == nil {
		t.Fatalf("expected a card example in refusal: %v", response)
	}
	raw, err := json.Marshal(response["example"])
	if err != nil {
		t.Fatal(err)
	}
	var example experiencecard.Card
	if err := json.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	if err := example.Validate(); err != nil {
		t.Fatalf("invalid example: %v", err)
	}
	f.wantStatus(t, "in_progress")
	updateIssueForTest(t, f.issueID, update).Want(http.StatusOK)
	f.wantStatus(t, "done")
}

func TestExperienceCloseGateBatchAndReopen(t *testing.T) {
	enableExperienceCloseGate(t)
	f := newBlockedWaitFixture(t, "experience card lifecycle")
	for _, dryRun := range []bool{true, false} {
		result := f.batchToBlocked(t, map[string]any{"status": "done"}, map[string]any{"dry_run": dryRun})
		if result.Updated != 0 || len(result.Results) != 1 ||
			result.Results[0].Code != experienceCardRequiredCode || result.Results[0].Example == nil {
			t.Fatalf("batch dry_run=%t: %+v", dryRun, result)
		}
		f.wantStatus(t, "in_progress")
	}

	path := "/api/issues/" + f.issueID + "/experience-card"
	put := func(card experiencecard.Card, want int) {
		req := agentRequest(http.MethodPut, path, card, f.agentID, f.taskID)
		testutil.Call(t, testHandler.PutIssueExperienceCard, withURLParam(req, "id", f.issueID)).Want(want)
	}
	card := experienceExample()
	card.Evidence = nil
	put(card, http.StatusUnprocessableEntity)
	card = experienceExample()
	put(card, http.StatusOK)
	put(card, http.StatusOK)

	var payload []byte
	dbfx.QueryRow(t, "SELECT experience_card FROM issue WHERE id=$1", f.issueID).Scan(&payload)
	var stored storedExperienceCard
	if err := json.Unmarshal(payload, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Writers) != 1 || stored.Writers[0] != (experienceWriter{AgentID: f.agentID, RunID: f.taskID}) {
		t.Fatalf("want one authenticated writer after retry, got %+v", stored.Writers)
	}
	get := newRequest(http.MethodGet, path, nil)
	testutil.Call(t, testHandler.GetIssueExperienceCard, withURLParam(get, "id", f.issueID)).Want(http.StatusOK)
	update := map[string]any{"status": "done"}
	agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, update).Want(http.StatusOK)
	agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, update).Want(http.StatusOK)
	updateIssueForTest(t, f.issueID, map[string]any{"status": "in_progress"}).Want(http.StatusOK)
	agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, update).Want(http.StatusUnprocessableEntity)
	put(card, http.StatusOK)
	agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, update).Want(http.StatusOK)
}

func TestExperienceCloseGateDefaultsOff(t *testing.T) {
	seedTestCatalog(t)
	f := newBlockedWaitFixture(t, "experience gate defaults off")
	agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, map[string]any{"status": "done"}).Want(http.StatusOK)
	f.wantStatus(t, "done")
}

func TestExperienceCloseGateCustomStatusAndCreate(t *testing.T) {
	enableExperienceCloseGate(t)
	dbfx.Exec(t, `INSERT INTO issue_status (workspace_id, key, name, category, color, position)
		VALUES ($1, 'completed_example', 'Completed example', 'done', '#888888', 60)`, testWorkspaceID)
	dbfx.Cleanup(t, "DELETE FROM issue_status WHERE workspace_id=$1 AND key='completed_example'", testWorkspaceID)
	const doneStatus = "completed_example"
	workflow := createTestWorkflow(t, "Experience closure "+workflowTestSuffix(), "in_progress", doneStatus)
	projectID := createWorkflowTestProject(t, "Experience closure")
	setProjectWorkflow(t, projectID, map[string]any{"workflow_id": workflow.ID}).Want(http.StatusOK)
	f := newBlockedWaitFixture(t, "experience gate and custom done")
	dbfx.Exec(t, "UPDATE issue SET project_id=$2 WHERE id=$1", f.issueID, projectID)

	refusal := agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, map[string]any{"status": doneStatus}).
		Want(http.StatusUnprocessableEntity).Map()
	if refusal["code"] != experienceCardRequiredCode {
		t.Fatalf("unexpected status refusal: %v", refusal)
	}

	request := agentRequest(http.MethodPost, "/api/issues?workspace_id="+testWorkspaceID, map[string]any{
		"title": "Cannot create in done", "status": doneStatus, "project_id": projectID,
	}, f.agentID, f.taskID)
	body := testutil.Call(t, testHandler.CreateIssue, request).Want(http.StatusUnprocessableEntity).Map()
	if body["code"] != experienceCardRequiredCode {
		t.Fatalf("unexpected refusal: %v", body)
	}
}
