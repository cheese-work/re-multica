package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// A run that follows one on another machine starts without its session. With an
// ordered list nobody may have asked for the move, so the run is told; without
// a list the answer stays what it was.
func TestRunAfterFallbackIsToldItsSessionIsGone(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	runtimeID, ownerID, _ := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	oldRuntime := fx.Runtime(t, "left machine", testutil.Cols{"owner_id": ownerID})
	agentID := fx.Agent(t, "session-agent", runtimeID, testutil.Cols{"owner_id": ownerID, "max_concurrent_tasks": 5})
	issueRun := testutil.Cols{"issue_id": fx.Issue(t, "continued")}
	chatRun := testutil.Cols{"chat_session_id": fx.ChatSession(t, agentID, testutil.Cols{"creator_id": ownerID})}
	for _, scope := range []testutil.Cols{issueRun, chatRun} {
		fx.Task(t, agentID, scope, testutil.Cols{"runtime_id": oldRuntime, "status": "completed", "session_id": "old-session",
			"started_at": testutil.Raw("now() - interval '1 hour'"), "completed_at": testutil.Raw("now() - interval '50 minutes'")})
	}
	runtime, err := testHandler.Queries.GetAgentRuntime(ctx, util.MustParseUUID(runtimeID))
	if err != nil {
		t.Fatal(err)
	}
	for _, ordered := range []bool{false, true} {
		if ordered {
			fx.InsertNoID(t, "agent_runtime_pool_member", testutil.Cols{"agent_id": agentID, "runtime_id": runtimeID, "workspace_id": testWorkspaceID, "position": 0},
				"agent_id = $1", agentID)
		}
		for name, scope := range map[string]testutil.Cols{"issue": issueRun, "chat": chatRun} {
			next := fx.Task(t, agentID, scope, testutil.Cols{"runtime_id": runtimeID, "status": "dispatched", "dispatched_at": testutil.Raw("now()")})
			if name == "chat" {
				fx.Exec(t, `UPDATE agent_task_queue SET chat_input_task_id = id WHERE id = $1`, next)
				fx.Insert(t, "chat_message", testutil.Cols{"chat_session_id": scope["chat_session_id"], "role": "user", "content": "go on", "task_id": next})
			}
			task, err := testHandler.Queries.GetAgentTask(ctx, util.MustParseUUID(next))
			if err != nil {
				t.Fatal(err)
			}
			resp, _, _, _, _, failure := testHandler.buildClaimedTaskResponse(newDaemonTokenRequest(http.MethodPost, "/claim", nil, testWorkspaceID, "fallback-test"), &task, runtime, runtimeID, testWorkspaceID)
			if failure != nil {
				t.Fatalf("%s: build claim: %+v", name, failure)
			}
			if resp.PriorSessionID != "" || resp.PriorSessionResumeUnavailable != ordered {
				t.Fatalf("%s, ordered=%v: session %q, unavailable=%v; want no session and unavailable=%v", name, ordered, resp.PriorSessionID, resp.PriorSessionResumeUnavailable, ordered)
			}
			fx.Exec(t, `UPDATE agent_task_queue SET status = 'cancelled' WHERE id = $1`, next)
		}
	}
}
