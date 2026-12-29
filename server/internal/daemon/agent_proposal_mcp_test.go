package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const proposalMCPTestAgent = "6f1c3a52-6a42-4c8e-9a7e-0d2f4b8c1e11"

type proposalRequest struct{ line, body string }

// startProposalMCP serves propose_agent_update for a task against a fake
// Multica server and returns the tool URL, the requests it received and the log.
func startProposalMCP(t *testing.T, task Task, status int, reply string) (string, *[]proposalRequest, *bytes.Buffer, context.CancelFunc) {
	t.Helper()
	var got []proposalRequest
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, proposalRequest{strings.Join([]string{r.Method, r.URL.Path, r.Header.Get("Authorization"),
			r.Header.Get("X-Workspace-ID"), r.Header.Get("X-Agent-ID"), r.Header.Get("X-Task-ID")}, " "), string(body)})
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(api.Close)
	var logs bytes.Buffer
	handler, tools, err := NewTaskAgentProposalMCPHandler(task, api.URL, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("build proposal tool: %v", err)
	}
	url, unbind := bindTestProposalMCP(t, task.ID, tools, handler)
	return url, &got, &logs, unbind
}

func bindTestProposalMCP(t *testing.T, taskID string, tools []PluginHookTool, handler http.Handler) (string, func()) {
	t.Helper()
	proxy := newDaemonSessionMCPProxy(true, nil)
	t.Cleanup(proxy.Close)
	addr, slot, err := proxy.AcquireFreshSlot()
	if err != nil {
		t.Fatal(err)
	}
	route := "task/" + pluginHookToolsDigest(tools)
	unbind, err := proxy.BindTurn(t.Context(), slot, taskID, map[string]sessionMCPRoute{
		route: {kind: sessionMCPRouteHandler, serverName: agentProposalMCPServer, handler: handler},
	})
	if err != nil {
		t.Fatal(err)
	}
	return "http://" + addr + "/s/" + slot + "/" + route, unbind
}

func postMCP(t *testing.T, url, body string) map[string]any {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	var decoded map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return decoded
}

func proposalTask() Task {
	return Task{ID: "task-1", AgentID: "agent-1", WorkspaceID: "ws-1", AuthToken: "mat_task_token_123"}
}

func callProposeTool(t *testing.T, url, args string) map[string]any {
	t.Helper()
	response := postMCP(t, url, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"propose_agent_update","arguments":`+args+`}}`)
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("no tool result: %v", response)
	}
	return result
}

// The tool sends the body `multica agent propose-update` sends for the same
// fields, with the run's identity, and returns the server's proposal.
func TestProposeAgentUpdateToolSubmitsTheCLIRequest(t *testing.T) {
	url, got, logs, _ := startProposalMCP(t, proposalTask(), http.StatusCreated, `{"id":"p1","status":"pending"}`)

	list := postMCP(t, url, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools, _ := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "propose_agent_update" {
		t.Fatalf("tools = %v", list)
	}

	result := callProposeTool(t, url, `{"agent_id":"`+proposalMCPTestAgent+`","runtime_id":"rt-2","model":"claude-sonnet-5-5","thinking_level":"","service_tier":"","custom_args":[],"reason":"Codex quota exhausted"}`)
	if result["isError"] == true || !strings.Contains(result["content"].([]any)[0].(map[string]any)["text"].(string), `"pending"`) {
		t.Fatalf("result = %v", result)
	}
	if len(*got) != 1 {
		t.Fatalf("requests = %v", *got)
	}
	// Same body as TestAgentProposeUpdateSendsOnlyChangedFlags in cmd/multica.
	if want := `{"runtime_id":"rt-2","model":"claude-sonnet-5-5","thinking_level":"","service_tier":"","custom_args":[],"reason":"Codex quota exhausted"}`; (*got)[0].body != want {
		t.Fatalf("body = %s\nwant %s", (*got)[0].body, want)
	}
	if want := "POST /api/agents/" + proposalMCPTestAgent + "/config-proposals Bearer mat_task_token_123 ws-1 agent-1 task-1"; (*got)[0].line != want {
		t.Fatalf("request = %s\nwant %s", (*got)[0].line, want)
	}
	if strings.Contains(logs.String(), "mat_task_token_123") {
		t.Fatalf("log exposes the task token: %s", logs.String())
	}
}

// Bad arguments are tool errors that never reach the server; a server refusal
// is a tool error without the token.
func TestProposeAgentUpdateToolRefusesUnsafeArguments(t *testing.T) {
	url, got, logs, _ := startProposalMCP(t, proposalTask(), http.StatusConflict, `{"error":"request_key was already used for a different proposal in this run"}`)
	for _, args := range []string{
		`{"reason":"r","model":""}`,
		`{"agent_id":"../../workspaces","reason":"r"}`,
		`{"agent_id":"` + proposalMCPTestAgent + `","reason":"r","model":null}`,
		`{"agent_id":"` + proposalMCPTestAgent + `","reason":"r","token":"mat_other"}`,
		`{"agent_id":"` + proposalMCPTestAgent + `","reason":"r","mcp_config":{}}`,
		// A second agent_id must not retarget the proposal, nor a case variant slip past exact keys.
		`{"agent_id":"` + proposalMCPTestAgent + `","reason":"r","thinking_level":"","agent_id":"7d0c9e1a-2b3c-4d5e-8f90-a1b2c3d4e5f6"}`,
		`{"agent_id":"` + proposalMCPTestAgent + `","reason":"r","MODEL":""}`,
		`{"agent_id":"` + proposalMCPTestAgent + `","reason":"r","model":"gpt-5.5","model":""}`,
		`{"agent_id":"` + proposalMCPTestAgent + `","reason":"r","mat_SYNTHETICMARKER0123456789":null}`,
	} {
		result := callProposeTool(t, url, args)
		text, _ := json.Marshal(result)
		if result["isError"] != true || strings.Contains(string(text), "SYNTHETICMARKER") {
			t.Fatalf("%s: result = %s", args, text)
		}
	}
	if len(*got) != 0 {
		t.Fatalf("invalid arguments reached the server: %v", *got)
	}
	if strings.Contains(logs.String(), "SYNTHETICMARKER") {
		t.Fatalf("log echoes a refused argument: %s", logs.String())
	}

	// Valid control: one clear reaches the server once, with exactly its fields.
	result := callProposeTool(t, url, `{"agent_id":"`+proposalMCPTestAgent+`","service_tier":"","reason":"changed","request_key":"k1"}`)
	if len(*got) != 1 || (*got)[0].body != `{"service_tier":"","reason":"changed","request_key":"k1"}` {
		t.Fatalf("valid clear sent %v, want one request", *got)
	}
	text, _ := json.Marshal(result)
	if result["isError"] != true || !strings.Contains(string(text), "409") || strings.Contains(string(text), "mat_task_token_123") {
		t.Fatalf("refusal = %s", text)
	}
	if strings.Contains(logs.String(), "mat_task_token_123") {
		t.Fatalf("log exposes the task token: %s", logs.String())
	}
}

// Without a task-scoped token the tool is not offered, and it stops with the task.
func TestProposeAgentUpdateToolIsBoundToTheRun(t *testing.T) {
	for _, token := range []string{"", "mdt_daemon_token", "mul_personal_token"} {
		task := proposalTask()
		task.AuthToken = token
		if handler, _, err := NewTaskAgentProposalMCPHandler(task, "http://127.0.0.1:1", nil); err == nil || handler != nil {
			t.Fatalf("token %q: built a proposal tool", token)
		}
	}

	url, _, _, unbind := startProposalMCP(t, proposalTask(), http.StatusCreated, `{}`)
	unbind()
	resp, err := http.Post(url, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unbound tool status = %d, want 503", resp.StatusCode)
	}
}

// runTask mounts the tool on the daemon session MCP proxy (upstream v0.17.1)
// and the tool names itself multica-task and submits with the run's identity.
// Without a task-scoped token no handler is built.
func TestProposeAgentUpdateHandlerServesASessionProxyRoute(t *testing.T) {
	var got []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get("X-Task-ID"))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"p1","status":"pending"}`))
	}))
	t.Cleanup(api.Close)

	handler, tools, err := NewTaskAgentProposalMCPHandler(proposalTask(), api.URL, nil)
	if err != nil || handler == nil || len(tools) != 1 || tools[0].Name != proposeAgentUpdateTool {
		t.Fatalf("handler=%v tools=%v err=%v", handler, tools, err)
	}
	url, _ := bindTestProposalMCP(t, proposalTask().ID, tools, handler)

	initialize := postMCP(t, url, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	info, _ := initialize["result"].(map[string]any)["serverInfo"].(map[string]any)
	if info["name"] != agentProposalMCPServer {
		t.Fatalf("serverInfo = %v", initialize)
	}
	result := callProposeTool(t, url, `{"agent_id":"`+proposalMCPTestAgent+`","model":"claude-sonnet-5-5","reason":"quota"}`)
	if result["isError"] == true {
		t.Fatalf("result = %v", result)
	}
	if want := "POST /api/agents/" + proposalMCPTestAgent + "/config-proposals Bearer mat_task_token_123 task-1"; len(got) != 1 || got[0] != want {
		t.Fatalf("requests = %v\nwant %s", got, want)
	}

	task := proposalTask()
	task.AuthToken = "mdt_daemon_token"
	if handler, _, err := NewTaskAgentProposalMCPHandler(task, api.URL, nil); err == nil || handler != nil {
		t.Fatalf("built a handler without a task-scoped token: %v", err)
	}
}
