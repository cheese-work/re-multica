package handler

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestAgentWritesRequireWorkspaceMcp(t *testing.T) {
	member := dbfx.User(t, "MCP policy member", "mcp-policy-member@example.test")
	dbfx.Member(t, testWorkspaceID, member, "member")
	runtime := dbfx.Runtime(t, "MCP policy runtime", testutil.Cols{"owner_id": member})
	agentID := dbfx.Agent(t, "MCP policy agent", runtime, testutil.Cols{"owner_id": member})
	config := map[string]any{"mcpServers": map[string]any{"fixture": map[string]string{"url": "https://fixture.example"}}}

	for _, tc := range []struct {
		name, actor, user, key string
		value                  any
		update                 bool
		want                   int
	}{
		{"member create", "", member, "mcp_config", config, false, http.StatusBadRequest},
		{"member update", "", member, "mcp_config", config, true, http.StatusBadRequest},
		{"task token create", "task_token", testUserID, "mcp_config", config, false, http.StatusForbidden},
		{"case insensitive create", "", testUserID, "MCP_CONFIG", config, false, http.StatusBadRequest},
		{"custom args create", "", testUserID, "custom_args", []string{"-c", "mcp_servers={}"}, false, http.StatusBadRequest},
		{"custom args update", "", member, "custom_args", []string{"--config=mcp_servers.fixture.enabled=false"}, true, http.StatusBadRequest},
		{"provider args create", "", testUserID, "custom_args", []string{"--additional-mcp-config", "{}"}, false, http.StatusBadRequest},
		{"plugin args update", "", member, "custom_args", []string{"--plugin-dir=fixture"}, true, http.StatusBadRequest},
		{"inline config env create", "", testUserID, "custom_env", map[string]string{"OPENCODE_CONFIG_CONTENT": "{}"}, false, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method, path, handler := http.MethodPost, "/api/agents", testHandler.CreateAgent
			runtimeID := testRuntimeID
			if tc.user == member {
				runtimeID = runtime
			}
			body := map[string]any{tc.key: tc.value, "name": tc.name, "runtime_id": runtimeID}
			if tc.update {
				method, path, handler = http.MethodPut, "/api/agents/"+agentID, testHandler.UpdateAgent
				body = map[string]any{tc.key: tc.value}
			}
			req := newRequest(method, path, body)
			req.Header.Set("X-User-ID", tc.user)
			req.Header.Set("X-Actor-Source", tc.actor)
			res := testutil.Call(t, handler, withURLParam(req, "id", agentID))
			if !tc.update && res.Code == http.StatusCreated {
				var created AgentResponse
				res.JSON(&created)
				dbfx.Cleanup(t, testutil.DeleteAgentByID, created.ID)
			}
			res.Want(tc.want)
		})
	}
}

func TestClaimTaskByRuntime_FiltersStoredMcpOverrides(t *testing.T) {
	ctx := t.Context()
	runtimeID := setupWorkspaceMcpClaimFixture(t, ctx, "mcp args", "")
	dbfx.Exec(t, `UPDATE agent SET custom_args = $1 WHERE runtime_id = $2`,
		`["-c", "model_reasoning_effort=high", "-c", "mcp_servers.fixture.enabled=true", "--config=mcp_servers={}", "-cmcp_servers.fixture.enabled=true", "--additional-mcp-config", "{}", "--plugin-dir=fixture", "--plugin-url", "fixture", "--verbose"]`, runtimeID)

	dbfx.Exec(t, `UPDATE agent SET custom_env = $1 WHERE runtime_id = $2`,
		`{"OPENCODE_CONFIG_CONTENT":"{}", "ORDINARY_SETTING":"kept"}`, runtimeID)

	code, task, raw := claimTaskForTest(t, runtimeID)
	if code != http.StatusOK || task == nil || task.Agent == nil {
		t.Fatalf("claim: %d %s", code, raw)
	}
	want := []string{"-c", "model_reasoning_effort=high", "--verbose"}
	if !reflect.DeepEqual(task.Agent.CustomArgs, want) {
		t.Fatalf("claim args = %q, want %q", task.Agent.CustomArgs, want)
	}
	if want := (map[string]string{"ORDINARY_SETTING": "kept"}); !reflect.DeepEqual(task.Agent.CustomEnv, want) {
		t.Fatal("claim should retain ordinary environment settings only")
	}

}

func TestAgentEnvWritesRequireWorkspaceMcp(t *testing.T) {
	agentID := createHandlerTestAgent(t, "MCP env policy", nil)
	env := map[string]string{"OPENCODE_CONFIG_CONTENT": "{}"}
	req := newRequest(http.MethodPut, "/api/agents/"+agentID+"/env", map[string]any{"custom_env": env})
	testutil.Call(t, testHandler.UpdateAgentEnv, withURLParam(req, "id", agentID)).Want(http.StatusBadRequest)

	if err := validateBatchAgentEnvRequest(&BatchUpdateAgentEnvRequest{AgentIDs: []string{agentID}, Set: env}); err == nil {
		t.Error("batch env validation accepted inline runtime config")
	}
}
