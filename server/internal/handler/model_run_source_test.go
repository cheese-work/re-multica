package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/modelconnection"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestManagedModelSourceFollowsRunVisibility(t *testing.T) {
	f := newPrivateProjectFixture(t)
	id := dbfx.Task(t, seededHandlerTestAgent(t), testutil.Cols{
		"issue_id": f.secretIssue, "runtime_id": testRuntimeID, "dispatched_at": "2027-01-01T00:00:00Z",
	})
	dbfx.Exec(t, "INSERT INTO model_run_attempt (task_id, claim_at, model, requests, charge_microusd) SELECT id, dispatched_at, $2, 2, 600 FROM agent_task_queue WHERE id=$1", id, modelconnection.Opus)
	h := modelSourceTestHandler(t)

	for _, tc := range []struct {
		user, role string
		status     int
	}{
		{testUserID, "admin", http.StatusOK},
		{f.insider, "member", http.StatusOK},
		{f.outsider, "member", http.StatusNotFound},
	} {
		req := withURLParam(asUser(newRequest(http.MethodGet, "/api/tasks/"+id+"/model-source", nil), tc.user), "taskId", id)
		req = req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, db.Member{Role: tc.role}))
		res := testutil.Call(t, h.ModelSource, req).Want(tc.status)
		if tc.status == http.StatusOK {
			var got modelconnection.RunModelSource
			res.JSON(&got)
			if got.Source != "multica" || got.Model == nil || *got.Model != modelconnection.Opus ||
				got.Requests == nil || *got.Requests != 2 || got.Charge == nil || *got.Charge != 600 {
				t.Fatalf("%s model source = %+v", tc.role, got)
			}
		}
	}
}

func TestManagedModelSourceRecordsClaimBeforeLease(t *testing.T) {
	id, runtimeID, generation := startClaimFixture(t, "dispatched")
	dbfx.Exec(t, "INSERT INTO model_connection (workspace_id, runtime_id, pilot_generation, credential, enabled) VALUES ($1,$2,0,'fixture',true)", testWorkspaceID, runtimeID)
	dbfx.Cleanup(t, "DELETE FROM model_connection WHERE workspace_id=$1", testWorkspaceID)
	h := modelSourceTestHandler(t)
	start := func(model string) {
		req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/tasks/"+id+"/start", map[string]any{
			"runtime_id": runtimeID, "dispatched_at": generation.Format(time.RFC3339Nano),
			"capabilities": []string{modelconnection.Capability}, "model": model,
		}), "taskId", id)
		var got AgentTaskResponse
		testutil.Call(t, h.StartTask, req).Want(http.StatusOK).JSON(&got)
		if !got.ModelConnection {
			t.Fatal("start did not select the managed connection")
		}
	}
	start(modelconnection.Sonnet)
	start(modelconnection.Opus)
	got, err := h.ModelConnections.Source(t.Context(), parseUUID(id))
	if err != nil || got.Model == nil || *got.Model != modelconnection.Sonnet {
		t.Fatalf("model should be recorded before opening a lease and survive start replay: %+v, %v", got, err)
	}
}

func modelSourceTestHandler(t *testing.T) Handler {
	t.Helper()
	h := *testHandler
	t.Setenv("MULTICA_MODEL_CONNECTION_UPSTREAM", "")
	h.ModelConnections, _ = modelconnection.FromEnvironment(h.DB, nil)
	return h
}
