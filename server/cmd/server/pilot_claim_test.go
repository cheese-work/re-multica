package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestPilotClaimProjection(t *testing.T) {
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	f.WorkspaceID = f.Workspace(t, "Pilot projection", "pilot-"+uuid.NewString())
	f.Member(t, f.WorkspaceID, f.UserID, "owner")
	daemon := uuid.NewString()
	runtime := f.Runtime(t, "Pilot", testutil.Cols{"provider": "codex", "daemon_id": daemon, "pilot_generation": 1})
	linux := f.Runtime(t, "Linux", testutil.Cols{"provider": "claude", "daemon_id": daemon})
	agent := f.Agent(t, "Fixture", linux, testutil.Cols{
		"custom_env_sealed": []byte("broken-canary"),
		"custom_args":       testutil.Raw(`'["canary-arg"]'`),
		"runtime_config":    testutil.Raw(`'{"nested":{"key":"canary-runtime"}}'`),
		"mcp_config":        testutil.Raw(`'{"env":{"key":"canary-mcp"}}'`),
	})
	mcp := f.Insert(t, "workspace_mcp_server", testutil.Cols{"workspace_id": f.WorkspaceID, "name": "Canary", "config": testutil.Raw(`'{"command":"fixture","env":{"TOKEN":"canary-bound"}}'`)})
	f.InsertNoID(t, "agent_mcp_server", testutil.Cols{"agent_id": agent, "server_id": mcp}, "server_id=$1", mcp)
	f.Exec(t, `UPDATE workspace SET settings='{"nested":{"token":"canary-settings"}}' WHERE id=$1`, f.WorkspaceID)
	issue := f.Issue(t, "Pilot issue")
	f.Exec(t, `INSERT INTO pilot_runtime_pin (workspace_id,issue_id,agent_id,runtime_id,generation,model) VALUES ($1,$2,$3,$4,1,'approved')`, f.WorkspaceID, issue, agent, runtime)
	f.Cleanup(t, "DELETE FROM pilot_runtime_pin WHERE issue_id=$1", issue)
	overlay := testutil.Raw(`'{"mcpServers":{"multica_apps":{"type":"http","url":"https://canary-overlay.example/mcp"}}}'`)
	task := f.Task(t, agent, testutil.Cols{"runtime_id": linux, "runtime_mcp_overlay": overlay, "runtime_connected_apps": testutil.Raw(`'[{"name":"canary-app"}]'`), "issue_id": issue, "originator_user_id": f.UserID, "accountable_user_id": f.UserID, "context": testutil.Raw(`'{"extra":"canary-context"}'`)})
	f.Cleanup(t, "DELETE FROM task_token WHERE task_id=$1", task)
	token := insertPilotTestToken(t, f, "mdt_", "daemon_token", runtime, testutil.Cols{"daemon_id": daemon, "owner_id": f.UserID})
	flags := featureflag.NewStaticProvider()
	flags.Set(featureflags.ComposioMCPApps, featureflag.Rule{Default: true})
	flags.Set(featureflags.PluginsV1, featureflag.Rule{Default: true})
	router, h := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	call := func(method, path string, body any, want int) string {
		t.Helper()
		req := testutil.JSONRequest(method, "/api/daemon/"+path, body)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want || strings.Contains(rec.Body.String(), "canary") {
			t.Fatalf("%s got %d want %d or leaked canary", path, rec.Code, want)
		}
		return rec.Body.String()
	}
	base := "runtimes/" + runtime + "/tasks/"
	foreign := f.Task(t, agent, testutil.Cols{"runtime_id": linux, "issue_id": f.Issue(t, "Other"), "status": "completed"})
	batch := map[string]any{"runtime_ids": []string{runtime}, "daemon_id": daemon, "max_tasks": 1, "held_task_ids": []string{}}
	call("POST", "runtimes/"+linux+"/tasks/claim", nil, 403)
	call("POST", "claim", map[string]any{"runtime_ids": []string{linux, runtime}, "daemon_id": daemon, "max_tasks": 1}, 403)
	call("GET", "tasks/"+foreign+"/status", nil, 403)
	call("POST", "tasks/"+foreign+"/start", nil, 403)
	call("GET", "workspaces", nil, 403)
	call("GET", "workspaces/"+f.WorkspaceID+"/repos", nil, 403)
	call("POST", base+task+"/skill-bundles/resolve", nil, 403)
	if !strings.Contains(call("GET", base+"pending", nil, 200), task) {
		t.Fatal("pending missing")
	}
	path := "tasks/" + task + "/"
	read := func(raw string) map[string]any { return readPilotClaim(t, task, agent, runtime, issue, raw) }
	first := read(call("POST", base+"claim", nil, 200))
	call("POST", base+task+"/prepare-lease", nil, 200)
	read(call("POST", "claim", batch, 200))
	f.Exec(t, "UPDATE agent_task_queue SET dispatched_at=now()-interval '10 minutes',prepare_lease_expires_at=NULL WHERE id=$1", task)
	delete(batch, "held_task_ids")
	read(call("POST", "tasks/claim", batch, 200))
	batch["held_task_ids"] = []string{}
	call("POST", path+"start", first, 409)
	call("POST", path+"start", map[string]any{}, 403)
	call("POST", "heartbeat", map[string]string{"runtime_id": linux}, 403)
	call("POST", "heartbeat", batch, 200)
	server := httptest.NewServer(router)
	defer server.Close()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/daemon/ws?runtime_ids=" + runtime
	header := http.Header{"Authorization": {"Bearer " + token}}
	if c, res, err := websocket.DefaultDialer.Dial(wsURL+","+linux, header); err == nil || res == nil || res.StatusCode != 403 {
		if c != nil {
			c.Close()
		}
		t.Fatal("foreign WS runtime")
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
	send := func(kind string, payload any) {
		t.Helper()
		if err := conn.WriteJSON(map[string]any{"type": kind, "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(kind string) string {
		t.Helper()
		var msg protocol.Message
		if err := conn.ReadJSON(&msg); err != nil || msg.Type != kind || strings.Contains(string(msg.Payload), foreign) {
			t.Fatalf("expected %s got %s %v", kind, msg.Type, err)
		}
		return string(msg.Payload)
	}
	rpc := func(method string, body any, status int) string {
		t.Helper()
		send(protocol.EventDaemonRPCRequest, map[string]any{"request_id": uuid.NewString(), "method": method, "body": body})
		var reply protocol.RPCResponsePayload
		if json.Unmarshal([]byte(receive(protocol.EventDaemonRPCResponse)), &reply) != nil || reply.Status != status {
			t.Fatalf("RPC %s status %d", method, reply.Status)
		}
		return string(reply.Body)
	}
	send(protocol.EventDaemonHeartbeat, map[string]any{"runtime_id": runtime})
	receive(protocol.EventDaemonHeartbeatAck)
	rpc("tasks.unknown", batch, 404)
	start := read(rpc("tasks.claim", batch, 200))
	check := map[string]any{"task_ids": []string{task, foreign}}
	if !strings.Contains(rpc("tasks.check", check, 200), task) {
		t.Fatal("WS check missing task")
	}
	h.DaemonHub.NotifyTaskAvailable(runtime, foreign)
	h.DaemonHub.NotifyTaskAvailable(runtime, task)
	if !strings.Contains(receive(protocol.EventDaemonTaskAvailable), task) {
		t.Fatal("missing authorized push")
	}
	f.Exec(t, "UPDATE agent_runtime SET pilot_generation=2 WHERE id=$1", runtime)
	call("POST", path+"start", start, 401)
	call("POST", base+"claim", nil, 401)
	if f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE id=$1 AND status='dispatched' AND started_at IS NULL", task) != 1 {
		t.Fatal("denied generation changed state")
	}
	f.Exec(t, "UPDATE agent_runtime SET pilot_generation=1 WHERE id=$1", runtime)
	call("POST", path+"start", start, 200)
	var started time.Time
	f.QueryRow(t, "SELECT started_at FROM agent_task_queue WHERE id=$1", task).Scan(&started)
	call("POST", path+"start", start, 200)
	if f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE id=$1 AND started_at=$2 AND status='running'", task, started) != 1 {
		t.Fatal("start replay changed the run")
	}
	call("GET", path+"status", nil, 200)
	call("POST", path+"progress", nil, 200)
	call("POST", path+"messages", map[string]any{"messages": []any{}}, 200)
	comment := f.Comment(t, issue, "approved supplement")
	f.InsertNoID(t, "task_supplement", testutil.Cols{"task_id": task, "workspace_id": f.WorkspaceID, "issue_id": issue, "comment_id": comment, "author_id": f.UserID, "client_request_id": uuid.NewString(), "status": "pending"}, "comment_id=$1", comment)
	if !strings.Contains(call("POST", path+"supplements/claim", map[string]any{}, 200), "approved supplement") {
		t.Fatal("missing supplement")
	}
	call("POST", path+"supplements/"+comment+"/ack", map[string]any{"delivered": true}, 200)
	call("GET", path+"gc-check", nil, 200)
	call("POST", "workspaces/"+f.WorkspaceID+"/gc-check", check, 403)
	call("POST", "workspaces/"+f.WorkspaceID+"/gc-check", map[string]any{"task_ids": []string{task}}, 200)
	call("GET", "issues/"+issue+"/gc-check", nil, 200)
	call("GET", "issues/"+uuid.NewString()+"/gc-check", nil, 403)
	if f.Count(t, "SELECT count(*) FROM task_token WHERE task_id=$1", task) != 0 || f.Count(t, "SELECT count(*) FROM daemon_token WHERE workspace_id=$1", f.WorkspaceID) != 1 {
		t.Fatal("wrong token minted")
	}
	f.Exec(t, "UPDATE pilot_runtime_pin SET generation=2 WHERE issue_id=$1", issue)
	call("POST", path+"start", start, 403)
	call("GET", path+"status", nil, 403)
	send(protocol.EventDaemonRPCRequest, map[string]any{"request_id": "revoked", "method": "tasks.check", "body": check})
	if _, _, err := conn.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure, websocket.ClosePolicyViolation) {
		t.Fatal("expected revoked connection close")
	}
	f.Exec(t, "UPDATE pilot_runtime_pin SET generation=1 WHERE issue_id=$1", issue)
	call("POST", path+"complete", map[string]any{"output": "ok"}, 200)
	task = f.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": linux, "retry_of_task_id": task, "originator_user_id": f.UserID, "accountable_user_id": f.UserID})
	read(call("POST", base+"claim", nil, 200))
	call("POST", "runtimes/"+linux+"/recover-orphans", nil, 403)
	if !strings.Contains(call("POST", "runtimes/"+runtime+"/recover-orphans", nil, 200), `"orphaned":1`) {
		t.Fatal("retry recovery failed")
	}
	if f.Count(t, "SELECT count(*) FROM task_token WHERE task_id=$1", task) != 0 {
		t.Fatal("retry minted token")
	}
	checkPilotLinuxControl(t, f, router, agent, daemon, linux, overlay)
}

func checkPilotLinuxControl(t *testing.T, f *testutil.Fixture, router http.Handler, agent, daemon, linux string, overlay testutil.Raw) {
	t.Helper()
	// Same agent, ordinary issue. A valid Linux configuration must still reach the daemon.
	f.Exec(t, `UPDATE agent SET custom_env_sealed=NULL,custom_env='{"SAFE":"canary-env"}' WHERE id=$1`, agent)
	linuxTask := f.Task(t, agent, testutil.Cols{"runtime_mcp_overlay": overlay, "issue_id": f.Issue(t, "Linux control"), "runtime_id": linux, "originator_user_id": f.UserID, "accountable_user_id": f.UserID})
	f.Cleanup(t, "DELETE FROM task_token WHERE task_id=$1", linuxTask)
	ordinary := insertPilotTestToken(t, f, "mdt_", "daemon_token", "", testutil.Cols{"daemon_id": daemon, "owner_id": f.UserID})
	req := testutil.JSONRequest("POST", "/api/daemon/runtimes/"+linux+"/tasks/claim", nil)
	req.Header.Set("Authorization", "Bearer "+ordinary)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	// Linux uses workspace MCP bindings and ignores obsolete agent-local MCP.
	if strings.Contains(rec.Body.String(), "canary-mcp") {
		t.Fatal("Linux resurrected obsolete MCP config")
	}
	for _, marker := range []string{linuxTask, "canary-env", "canary-arg", "canary-runtime", "canary-bound", "canary-overlay", "auth_token"} {
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), marker) {
			t.Errorf("Linux claim HTTP %d missing %s", rec.Code, marker)
		}
	}
}

func readPilotClaim(t *testing.T, task, agent, runtime, issue, raw string) map[string]any {
	t.Helper()
	var resp struct {
		Task  map[string]any
		Tasks []map[string]any
	}
	if json.Unmarshal([]byte(raw), &resp) != nil || strings.Contains(raw, "canary") {
		t.Fatal("invalid or unsafe claim")
	}
	if len(resp.Tasks) == 1 {
		resp.Task = resp.Tasks[0]
	}
	c := resp.Task
	if c["id"] != task || c["runtime_id"] != runtime || c["issue_id"] != issue || c["dispatched_at"] == nil {
		t.Fatal("missing pinned claim")
	}
	a := c["agent"].(map[string]any)
	if a["model"] != "approved" || a["id"] != agent {
		t.Fatal("wrong agent")
	}
	for k := range a {
		switch k {
		case "id", "name", "instructions", "model", "thinking_level", "service_tier":
		default:
			t.Fatalf("unknown agent key %s", k)
		}
	}
	for k := range c {
		switch k {
		case "agent", "id", "agent_id", "issue_id", "runtime_id", "workspace_id", "workspace_slug", "issue_title", "status", "dispatched_at", "start_claim_supported", "project_id":
		default:
			t.Fatalf("unexpected key %s", k)
		}
	}
	return map[string]any{"runtime_id": runtime, "dispatched_at": c["dispatched_at"], "capabilities": []string{"task-supplement-v1"}}
}

func TestPilotCommentCompletion(t *testing.T) {
	for _, midRun := range []bool{false, true} {
		t.Run(map[bool]string{false: "trigger only", true: "new mention"}[midRun], func(t *testing.T) {
			f := testutil.New(testPool, testWorkspaceID, testUserID)
			f.WorkspaceID = f.Workspace(t, "Pilot comments", "pilot-"+uuid.NewString())
			f.Member(t, f.WorkspaceID, f.UserID, "owner")
			daemon := uuid.NewString()
			runtime := f.Runtime(t, "Pilot", testutil.Cols{"provider": "codex", "daemon_id": daemon, "pilot_generation": 1})
			linux := f.Runtime(t, "Linux", testutil.Cols{"provider": "claude", "daemon_id": daemon})
			agent := f.Agent(t, "Fixture", linux)
			issue := f.Issue(t, "Pilot issue")
			f.Exec(t, `INSERT INTO pilot_runtime_pin (workspace_id,issue_id,agent_id,runtime_id,generation,model) VALUES ($1,$2,$3,$4,1,'approved')`, f.WorkspaceID, issue, agent, runtime)
			f.Cleanup(t, "DELETE FROM pilot_runtime_pin WHERE issue_id=$1", issue)
			mention := "[@Fixture](mention://agent/" + agent + ")"
			trigger := f.Comment(t, issue, mention)
			task := f.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": linux, "trigger_comment_id": trigger, "comment_thread_id": trigger, "originator_user_id": f.UserID, "accountable_user_id": f.UserID})
			token := insertPilotTestToken(t, f, "mdt_", "daemon_token", runtime, testutil.Cols{"daemon_id": daemon, "owner_id": f.UserID})
			router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
			post := func(path string, body any) string {
				t.Helper()
				req := testutil.JSONRequest("POST", "/api/daemon/"+path, body)
				req.Header.Set("Authorization", "Bearer "+token)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != 200 {
					t.Fatalf("%s got %d", path, rec.Code)
				}
				return rec.Body.String()
			}
			claim := post("runtimes/"+runtime+"/tasks/claim", nil)
			post("tasks/"+task+"/start", readPilotClaim(t, task, agent, runtime, issue, claim))
			var later string
			if midRun {
				later = f.Comment(t, issue, mention+" follow up", testutil.Cols{"parent_id": trigger})
			}
			f.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1 AND status='queued'", issue)
			post("tasks/"+task+"/complete", map[string]string{"output": "ok"})
			const queued = "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND status='queued'"
			want := 0
			if midRun {
				want = 1
				if f.Count(t, queued+" AND trigger_comment_id=$2 AND NOT ($3 = ANY(coalesced_comment_ids))", issue, later, trigger) != 1 {
					t.Error("expected the new mention to trigger the follow-up")
				}
			}
			if got := f.Count(t, queued, issue); got != want {
				t.Fatalf("queued %d follow-ups, want %d", got, want)
			}
		})
	}
}
