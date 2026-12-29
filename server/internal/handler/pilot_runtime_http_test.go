package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestPilotRuntimeHTTPClaimAndStart(t *testing.T) {
	if testHandler == nil {
		t.Fatal("PostgreSQL is required for pilot routing tests")
	}
	standard := dbfx.Runtime(t, "Pilot fixture standard runtime", testutil.Cols{"provider": "codex"})
	reserved := dbfx.Runtime(t, "Pilot fixture reserved runtime", testutil.Cols{"provider": "codex", "pilot_generation": 1})
	agent := dbfx.Agent(t, "Pilot routing HTTP", standard, testutil.Cols{"model": "standard-model"})
	issue := dbfx.Issue(t, "Pilot routing HTTP")
	dbfx.Task(t, agent, testutil.Cols{
		"issue_id": issue, "runtime_id": standard, "status": "completed",
		"started_at": testutil.Raw("now()"), "completed_at": testutil.Raw("now()"),
		"session_id": "previous-session", "work_dir": "/previous-workdir",
	})
	dbfx.Exec(t, `INSERT INTO pilot_runtime_pin (workspace_id, issue_id, agent_id, runtime_id, generation, model)
		VALUES ($1, $2, $3, $4, 1, 'approved-model')`, testWorkspaceID, issue, agent, reserved)
	dbfx.Cleanup(t, "DELETE FROM pilot_runtime_pin WHERE issue_id = $1", issue)
	task := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": standard})

	var response struct {
		Tasks []AgentTaskResponse `json:"tasks"`
	}
	testutil.Call(t, testHandler.ClaimTasksByRuntime, batchClaimRequest(testWorkspaceID, []string{standard}, 1, "")).
		Want(http.StatusOK).JSON(&response)
	if len(response.Tasks) != 0 {
		t.Fatal("standard runtime claimed the pinned task")
	}
	testutil.Call(t, testHandler.ClaimTasksByRuntime, batchClaimRequest(testWorkspaceID, []string{reserved}, 1, "")).
		Want(http.StatusOK).JSON(&response)
	if len(response.Tasks) != 1 {
		t.Fatalf("reserved runtime returned %d claims, want 1", len(response.Tasks))
	}
	claim := response.Tasks[0]
	if claim.ID != task || claim.RuntimeID != reserved || claim.Agent == nil || claim.Agent.Model != "approved-model" {
		t.Fatal("claim did not carry the approved runtime and model")
	}
	if claim.PriorSessionID != "" || claim.PriorWorkDir != "" || claim.DispatchedAt == nil {
		t.Fatal("claim did not carry a fresh session and a dispatch generation")
	}
	generation, err := time.Parse(time.RFC3339Nano, *claim.DispatchedAt)
	if err != nil {
		t.Fatal(err)
	}
	testutil.Call(t, testHandler.StartTask, startClaimRequest(task, standard, generation)).Want(http.StatusConflict)
	testutil.Call(t, testHandler.StartTask, startClaimRequest(task, reserved, generation)).Want(http.StatusOK)
	var status string
	dbfx.QueryRow(t, "SELECT status FROM agent_task_queue WHERE id = $1", task).Scan(&status)
	if status != "running" {
		t.Fatalf("task status = %s, want running", status)
	}
}
