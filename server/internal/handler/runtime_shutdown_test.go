package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func machineShutdownState(t *testing.T, actorID, runtimeID string) (int, machineShutdownResponse) {
	t.Helper()
	w := httptest.NewRecorder()
	req := newRequestAs(actorID, http.MethodGet, "/api/runtimes/"+runtimeID+"/shutdown-state", nil)
	testHandler.GetMachineShutdownState(w, withURLParam(req, "runtimeId", runtimeID))
	var resp machineShutdownResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return w.Code, resp
}

// The machine is free only when every runtime on its daemon is paused and idle,
// in every workspace the daemon serves.
func TestMachineShutdownStateCountsTheWholeMachine(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, ownerID, plainMemberID := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	daemonID := "shutdown-machine-" + runtimeID
	fx.Exec(t, `UPDATE agent_runtime SET daemon_id = $2 WHERE id = $1`, runtimeID, daemonID)
	sibling := fx.Runtime(t, "shutdown-sibling", testutil.Cols{"daemon_id": daemonID, "owner_id": plainMemberID, "provider": "codex"})
	agentID := fx.Agent(t, "shutdown-agent", sibling, testutil.Cols{"owner_id": plainMemberID})
	taskID := fx.Task(t, agentID, testutil.Cols{"runtime_id": sibling, "issue_id": fx.Issue(t, "running"), "status": "running", "started_at": testutil.Raw("now()")})
	fx.Task(t, agentID, testutil.Cols{"runtime_id": sibling, "issue_id": fx.Issue(t, "queued"), "status": "queued"})

	otherWS := fx.Workspace(t, "Shutdown elsewhere", "shutdown-elsewhere-"+runtimeID[:8])
	other := testutil.New(testPool, otherWS, ownerID)
	otherRT := other.Runtime(t, "shutdown-other", testutil.Cols{"daemon_id": daemonID, "owner_id": ownerID, "status": "online"})
	otherAgent := other.Agent(t, "shutdown-other-agent", otherRT, testutil.Cols{"owner_id": ownerID})
	otherTask := other.Task(t, otherAgent, testutil.Cols{"runtime_id": otherRT, "issue_id": other.Issue(t, "elsewhere"), "status": "running", "started_at": testutil.Raw("now()")})

	expect := func(step string, want machineShutdownResponse) {
		t.Helper()
		if code, got := machineShutdownState(t, ownerID, runtimeID); code != http.StatusOK || got != want {
			t.Fatalf("%s: got %d %+v, want %+v", step, code, got, want)
		}
	}

	if code, _ := machineShutdownState(t, plainMemberID, runtimeID); code != http.StatusForbidden {
		t.Fatalf("plain member: got %d, want 403", code)
	}
	expect("busy", machineShutdownResponse{Running: 1, TakingWork: true, Elsewhere: true})
	fx.Exec(t, `UPDATE agent_runtime SET paused_at = now() WHERE id = $1`, runtimeID)
	expect("a sibling still takes work", machineShutdownResponse{Running: 1, TakingWork: true, Elsewhere: true})
	fx.Exec(t, `UPDATE agent_runtime SET paused_at = now() WHERE id = $1`, sibling)
	expect("paused with a run", machineShutdownResponse{Running: 1, Elsewhere: true})
	fx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, taskID)
	expect("another workspace is online", machineShutdownResponse{Elsewhere: true})
	fx.Exec(t, `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, otherRT)
	expect("another workspace still holds a run", machineShutdownResponse{Elsewhere: true})
	fx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, otherTask)
	expect("free", machineShutdownResponse{})
}
