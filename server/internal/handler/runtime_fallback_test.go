package handler

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/multica-ai/multica/server/internal/agentsecret"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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

// A runtime change by hand is recorded for an agent with an order, so the sweep
// leaves it alone, and the settings used on the runtime it left are kept.
func TestManualRuntimeChangeWinsOverTheOrder(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	first, ownerID, _ := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	second := fx.Runtime(t, "second machine", testutil.Cols{"owner_id": ownerID, "provider": "claude"})
	for _, ordered := range []bool{false, true} {
		agentID := fx.Agent(t, "manual-agent", first, testutil.Cols{"owner_id": ownerID, "model": "in-use"})
		if ordered {
			for i, rt := range []string{first, second} {
				fx.InsertNoID(t, "agent_runtime_pool_member", testutil.Cols{"agent_id": agentID, "runtime_id": rt, "workspace_id": testWorkspaceID, "position": i, "model": "saved"},
					"agent_id = $1", agentID)
			}
		}
		w := httptest.NewRecorder()
		testHandler.UpdateAgent(w, withURLParam(newRequestAs(ownerID, http.MethodPut, "/api/agents/"+agentID, map[string]any{"runtime_id": second}), "id", agentID))
		if w.Code != http.StatusOK {
			t.Fatalf("switch runtime: %d %s", w.Code, w.Body.String())
		}
		last, err := testHandler.Queries.GetLastRuntimeMove(ctx, db.GetLastRuntimeMoveParams{AgentID: util.MustParseUUID(agentID), AppliedOnly: true})
		if !ordered {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("an agent without an order got a move record: %+v (err %v)", last, err)
			}
		} else {
			if err != nil || last.Reason != service.RuntimeMoveManual || uuidToString(last.ToRuntimeID) != second || uuidToString(last.FromRuntimeID) != first {
				t.Fatalf("last move = %+v (err %v), want a manual one", last, err)
			}
			var model string
			if err := testPool.QueryRow(ctx, `SELECT model FROM agent_runtime_pool_member WHERE agent_id = $1 AND runtime_id = $2`, agentID, first).Scan(&model); err != nil || model != "in-use" {
				t.Fatalf("entry left behind has model %q (err %v), want the one in use", model, err)
			}
		}
		fx.Exec(t, `DELETE FROM agent WHERE id = $1`, agentID)
	}
}

// Arguments kept per entry are credentials as much as the agent's own, so the
// maintenance command seals, rotates, restores and counts them too.
func TestAgentSecrets_CoverRuntimeOrder(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	key1, key2 := bytes.Repeat([]byte{0x41}, 32), bytes.Repeat([]byte{0x42}, 32)
	only1, err := agentsecret.NewStaticCodec(map[uint32][]byte{1: key1}, true)
	if err != nil {
		t.Fatal(err)
	}
	both, err := agentsecret.NewStaticCodec(map[uint32][]byte{1: key1, 2: key2}, true)
	if err != nil {
		t.Fatal(err)
	}
	runtimeID, ownerID, _ := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	agentID := fx.Agent(t, "sealed-order-agent", runtimeID, testutil.Cols{"owner_id": ownerID})
	const args = `["--api-key", "order-secret-0001"]`
	fx.InsertNoID(t, "agent_runtime_pool_member", testutil.Cols{"agent_id": agentID, "runtime_id": runtimeID, "workspace_id": testWorkspaceID, "position": 0, "custom_args": args},
		"agent_id = $1", agentID)
	read := func() (plain string, sealed []byte) {
		t.Helper()
		if err := testPool.QueryRow(ctx, `SELECT custom_args::text, custom_args_sealed FROM agent_runtime_pool_member WHERE agent_id = $1`, agentID).Scan(&plain, &sealed); err != nil {
			t.Fatal(err)
		}
		return plain, sealed
	}
	run := func(codec *agentsecret.Codec, dir agentsecret.Direction) {
		t.Helper()
		if _, err := agentsecret.Backfill(ctx, testHandler.Queries, codec, dir, 50); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { run(both, agentsecret.Decrypt) })
	run(only1, agentsecret.Encrypt)
	plain, sealed := read()
	if id, _ := agentsecret.KeyIDOf(sealed); id != 1 || plain != "[]" {
		t.Fatalf("after encrypt: plain %s, key %d; want a placeholder and key 1", plain, id)
	}
	run(both, agentsecret.Reencrypt)
	_, sealed = read()
	if id, _ := agentsecret.KeyIDOf(sealed); id != 2 {
		t.Fatalf("after reencrypt: key %d, want 2", id)
	}
	run(both, agentsecret.Decrypt)
	if plain, sealed = read(); sealed != nil || plain != args {
		t.Fatalf("after decrypt: %s, sealed %v", plain, sealed != nil)
	}
}

func TestCapacitySpillClaimDelivery(t *testing.T) {
	source := dbfx.Runtime(t, "source")
	target := dbfx.Runtime(t, "target")
	agent := dbfx.Agent(t, "spill-agent", source, testutil.Cols{"custom_args": `["--source"]`})
	issue := dbfx.Issue(t, "spilled run")
	dbfx.InsertNoID(t, "agent_runtime_pool_member", testutil.Cols{
		"agent_id": agent, "runtime_id": target, "workspace_id": testWorkspaceID,
		"position": 1, "authorized_by": testUserID, "model": "target-model", "custom_args": `["--target"]`,
	}, "agent_id = $1", agent)
	task := dbfx.Task(t, agent, testutil.Cols{
		"issue_id": issue, "runtime_id": target, "status": "queued",
		"capacity_spill_from_runtime_id": source, "capacity_spilled_at": testutil.Raw("now()"),
	})
	req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+target+"/tasks/claim", nil)
	var envelope struct {
		Task *AgentTaskResponse `json:"task"`
	}
	testutil.Call(t, testHandler.ClaimTaskByRuntime, withURLParam(req, "runtimeId", target)).Want(http.StatusOK).JSON(&envelope)
	if envelope.Task == nil || envelope.Task.ID != task || envelope.Task.RuntimeID != target || envelope.Task.CapacitySpillFromRuntimeID != source || (envelope.Task.Agent == nil || envelope.Task.Agent.Model != "target-model") {
		t.Fatalf("claim did not deliver the spilled run with its source: %+v", envelope.Task)
	}
	if args := envelope.Task.Agent.CustomArgs; len(args) != 1 || args[0] != "--target" {
		t.Fatal("spilled claim did not use the target runtime's saved arguments")
	}
}

func TestCapacitySpillRequeuesWhenPeerLeavesOrderBeforeDelivery(t *testing.T) {
	ctx := t.Context()
	source := dbfx.Runtime(t, "source")
	target := dbfx.Runtime(t, "target")
	agent := dbfx.Agent(t, "spill-agent", source)
	dbfx.InsertNoID(t, "agent_runtime_pool_member", testutil.Cols{
		"agent_id": agent, "runtime_id": target, "workspace_id": testWorkspaceID,
		"position": 1, "authorized_by": testUserID,
	}, "agent_id = $1", agent)
	task := dbfx.Task(t, agent, testutil.Cols{
		"issue_id": dbfx.Issue(t, "undelivered spill"), "runtime_id": target, "status": "queued",
		"capacity_spill_from_runtime_id": source, "capacity_spilled_at": testutil.Raw("now()"),
	})
	peer, err := testHandler.Queries.GetAgentRuntime(ctx, util.MustParseUUID(target))
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := testHandler.TaskService.ClaimTaskForRuntime(ctx, peer.ID)
	if err != nil || claimed == nil || uuidToString(claimed.ID) != task {
		t.Fatalf("peer claim = %v, %v, want %s", claimed, err, task)
	}
	dbfx.Exec(t, "DELETE FROM agent_runtime_pool_member WHERE agent_id = $1 AND runtime_id = $2", agent, target)
	_, failure, err := testHandler.finalizeClaimDelivery(ctx, claimed, peer, target, testWorkspaceID,
		nil, db.CreateTaskTokenParams{}, nil, false, nil)
	if err != nil || failure == nil || !failure.settled || failure.outcome != "capacity_spill_unavailable" {
		t.Fatalf("peer delivery = %+v, %v", failure, err)
	}
	if err := testHandler.ObserveRuntimeCapacity(ctx); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := testHandler.TaskService.ClaimTaskForRuntime(ctx, util.MustParseUUID(source))
	if err != nil || reclaimed == nil || reclaimed.ID != claimed.ID {
		t.Fatalf("source claim = %v, %v, want %s", reclaimed, err, task)
	}
}

func TestCapacityContinuationClaim(t *testing.T) {
	source := dbfx.Runtime(t, "source")
	target := dbfx.Runtime(t, "target")
	agent := dbfx.Agent(t, "spill-agent", source)
	project := dbfx.Project(t, "continuation")
	dbfx.Insert(t, "project_resource", testutil.Cols{"workspace_id": testWorkspaceID, "project_id": project, "resource_type": "github_repo", "resource_ref": `{"url":"https://github.com/sample/repo"}`})
	issue := dbfx.Issue(t, "follow up", testutil.Cols{"project_id": project})
	dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "status": "completed", "runtime_id": source, "session_id": "previous", "work_dir": "/original"})
	dbfx.InsertNoID(t, "agent_runtime_pool_member", testutil.Cols{
		"agent_id": agent, "runtime_id": target, "workspace_id": testWorkspaceID,
		"position": 1, "authorized_by": testUserID, "model": "target-model",
	}, "agent_id = $1", agent)
	task := dbfx.Task(t, agent, testutil.Cols{
		"issue_id": issue, "runtime_id": target, "status": "queued",
		"force_fresh_session": true, "context": `{"capacity_checkout_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","capacity_checkout_url":"https://github.com/sample/repo","capacity_checkout_branch":"feature"}`,
		"capacity_spill_from_runtime_id": source, "capacity_spilled_at": testutil.Raw("now()"),
	})
	req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+target+"/tasks/claim", nil)
	var envelope struct {
		Task *AgentTaskResponse `json:"task"`
	}
	testutil.Call(t, testHandler.ClaimTaskByRuntime, withURLParam(req, "runtimeId", target)).Want(http.StatusOK).JSON(&envelope)
	if envelope.Task == nil || len(envelope.Task.Repos) != 1 || envelope.Task.Repos[0].Ref != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || envelope.Task.PriorSessionID != "" || envelope.Task.PriorWorkDir != "" || envelope.Task.ID != task || envelope.Task.RuntimeID != target || envelope.Task.CapacitySpillFromRuntimeID != source || (envelope.Task.Agent == nil || envelope.Task.Agent.Model != "target-model") {
		t.Fatalf("claim did not deliver the spilled run with its source: %+v", envelope.Task)
	}
}
