package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestTaskSandboxLaunchKeepsFirstReport(t *testing.T) {
	runtimeID := dbfx.Runtime(t, "sandbox launch")
	agentID := dbfx.Agent(t, "sandbox launch", runtimeID)
	issueID := dbfx.Issue(t, "sandbox launch")
	for _, state := range []string{"on", "off"} {
		t.Run(state, func(t *testing.T) {
			taskID := dbfx.Task(t, agentID, testutil.Cols{
				"issue_id": issueID, "runtime_id": runtimeID, "status": "running",
			})
			dbfx.Exec(t, "UPDATE agent_task_queue SET started_at = now() WHERE id = $1", taskID)
			get := func() *protocol.SandboxLaunch {
				t.Helper()
				row, err := testHandler.Queries.GetAgentTask(context.Background(), parseUUID(taskID))
				if err != nil {
					t.Fatal(err)
				}
				return taskToResponse(row, testWorkspaceID).SandboxLaunch
			}
			send := func(report protocol.SandboxLaunch) *testutil.Response {
				t.Helper()
				req := withURLParam(newOwnerDaemonRequest(http.MethodPost,
					"/api/daemon/tasks/"+taskID+"/sandbox-launch", report), "taskId", taskID)
				return testutil.Call(t, testHandler.ReportTaskSandboxLaunch, req)
			}

			if got := get(); got != nil {
				t.Fatalf("run without a report has state %+v", got)
			}
			send(protocol.SandboxLaunch{State: "unknown"}).Want(http.StatusBadRequest)
			first := protocol.SandboxLaunch{State: state, HostMaintenance: state == "off"}
			send(first).Want(http.StatusNoContent)
			send(protocol.SandboxLaunch{State: map[string]string{"on": "off", "off": "on"}[state]}).Want(http.StatusNoContent)
			if got := get(); got == nil || *got != first {
				t.Fatalf("recorded state = %+v, want %+v", got, first)
			}
		})
	}
}

func TestTaskSandboxLaunchDoesNotFollowRetry(t *testing.T) {
	data := []byte(`{"sandbox_launch":{"task_id":"original","state":"on"}}`)
	if got := taskSandboxLaunch("retry", data); got != nil {
		t.Fatalf("retry inherited a report: %+v", got)
	}
}
