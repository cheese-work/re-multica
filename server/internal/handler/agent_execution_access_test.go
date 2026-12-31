package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestForeignAgentExecutionSettings(t *testing.T) {
	agentID, ownerID := agentEnvOwnerFixture(t, "execution-access-agent", "execution-access-owner@multica.test")
	adminID := createPermissionTestMember(t, "execution-access-admin@multica.test")
	if _, err := testPool.Exec(t.Context(), `UPDATE member SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, adminID); err != nil {
		t.Fatal(err)
	}

	const marker = "synthetic-mcp-marker"
	if _, err := testPool.Exec(t.Context(), `UPDATE agent SET mcp_config = $1 WHERE id = $2`, `{"server":"`+marker+`"}`, agentID); err != nil {
		t.Fatal(err)
	}
	serverID := createWorkspaceMcpServerForTest(t, "execution-access-server", `{"url":"https://example.test/mcp"}`)
	profileID := insertRuntimeProfileFixture(t, t.Context(), "Execution Access Profile", "codex", "company-codex")
	profileRuntime := insertProfileRuntimeFixture(t, t.Context(), profileID, "Execution Access Runtime", "codex")
	if _, err := testPool.Exec(t.Context(), `UPDATE agent SET runtime_id = $1 WHERE id = $2`, profileRuntime, agentID); err != nil {
		t.Fatal(err)
	}
	agentPath := "/api/agents/" + agentID
	workspacePath := "/api/workspaces/" + testWorkspaceID
	agentParams := []string{"id", agentID, "serverId", serverID}
	workspaceParams := []string{"id", testWorkspaceID, "serverId", serverID, "profileId", profileID}

	call := func(actor, method, path string, body any, handler http.HandlerFunc, params []string, want int) string {
		t.Helper()
		req := withURLParams(newRequestAs(actor, method, path, body), params...)
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != want {
			t.Errorf("%s %s: status %d, want %d", method, path, w.Code, want)
		}
		return w.Body.String()
	}
	// Exercise the real shared-server dependency.
	call(ownerID, http.MethodPost, agentPath+"/mcp-servers", map[string]any{"server_id": serverID}, testHandler.AddAgentMcpServer, agentParams, http.StatusOK)

	profilePath := workspacePath + "/runtime-profiles/" + profileID
	call(adminID, http.MethodPatch, profilePath, map[string]string{"display_name": "Renamed profile"}, testHandler.UpdateRuntimeProfile, workspaceParams, http.StatusOK)
	call(adminID, http.MethodPatch, profilePath, map[string]string{"daemon_id": "other"}, testHandler.UpdateRuntimeProfile, workspaceParams, http.StatusForbidden)
	call(adminID, http.MethodPatch, profilePath, map[string]bool{"enabled": false}, testHandler.UpdateRuntimeProfile, workspaceParams, http.StatusForbidden)
	call(adminID, http.MethodDelete, profilePath, nil, testHandler.DeleteRuntimeProfile, workspaceParams, http.StatusForbidden)
	for _, tc := range []struct {
		method, path string
		body         any
		handler      http.HandlerFunc
		params       []string
	}{
		{http.MethodGet, agentPath + "/env", nil, testHandler.GetAgentEnv, agentParams},
		{http.MethodPut, agentPath + "/env", map[string]any{"custom_env": map[string]string{}}, testHandler.UpdateAgentEnv, agentParams},
		{http.MethodPut, agentPath, map[string]any{"model": "other"}, testHandler.UpdateAgent, agentParams},
		{http.MethodPut, agentPath, map[string]any{"thinking_level": "high"}, testHandler.UpdateAgent, agentParams},
		{http.MethodPut, agentPath, map[string]any{"service_tier": "fast"}, testHandler.UpdateAgent, agentParams},
		{http.MethodPut, agentPath, map[string]any{"conversation_starters": []AgentConversationStarter{{Label: "Hello", Prompt: "Hello"}}}, testHandler.UpdateAgent, agentParams},
		{http.MethodPut, agentPath, map[string]any{"inſtructions": "A new instruction"}, testHandler.UpdateAgent, agentParams},
		{http.MethodPut, agentPath, map[string]any{"runtime_config": map[string]any{}}, testHandler.UpdateAgent, agentParams},
		{http.MethodPut, agentPath, map[string]any{"custom_args": []string{}}, testHandler.UpdateAgent, agentParams},
		{http.MethodPut, agentPath, map[string]any{"MCP_CONFIG": nil}, testHandler.UpdateAgent, agentParams},
		{http.MethodPut, agentPath + "/runtime-order", map[string]any{"entries": []any{}}, testHandler.PutAgentRuntimeOrder, agentParams},
		{http.MethodPost, agentPath + "/mcp-servers", map[string]any{"server_id": serverID}, testHandler.AddAgentMcpServer, agentParams},
		{http.MethodPut, agentPath + "/mcp-servers/" + serverID + "/enabled", map[string]any{"enabled": false}, testHandler.SetAgentMcpServerEnabled, agentParams},
		{http.MethodDelete, agentPath + "/mcp-servers/" + serverID, nil, testHandler.RemoveAgentMcpServer, agentParams},
		{http.MethodPut, workspacePath + "/mcp-servers/" + serverID, map[string]any{"config": map[string]string{"url": "https://other.example.test/mcp"}}, testHandler.UpdateWorkspaceMcpServer, workspaceParams},
		{http.MethodDelete, workspacePath + "/mcp-servers/" + serverID, nil, testHandler.DeleteWorkspaceMcpServer, workspaceParams},
		{http.MethodPatch, workspacePath + "/runtime-profiles/" + profileID, map[string]any{"command_name": "other-codex"}, testHandler.UpdateRuntimeProfile, workspaceParams},
		{http.MethodPut, workspacePath + "/runtime-profiles/" + profileID, map[string]any{"fixed_args": []string{}}, testHandler.UpdateRuntimeProfile, workspaceParams},
	} {
		call(adminID, tc.method, tc.path, tc.body, tc.handler, tc.params, http.StatusForbidden)
	}
	for _, dryRun := range []bool{true, false} {
		var result BatchUpdateAgentEnvResponse
		postBatchAgentEnv(t, adminID, map[string]any{
			"agent_ids": []string{agentID}, "unset": []string{"API_KEY"}, "dry_run": dryRun,
		}).Want(http.StatusOK).JSON(&result)
		if len(result.Results) != 1 || result.Results[0].Status != batchEnvStatusSkipped || result.Results[0].Reason != batchEnvReasonForbidden {
			t.Fatalf("batch must skip the foreign agent as forbidden (dry run %t)", dryRun)
		}
	}
	if _, exists := readAgentEnvForTest(t, agentID)["API_KEY"]; !exists {
		t.Fatal("a refused update removed the environment key")
	}

	for _, caller := range []struct {
		id     string
		reveal bool
	}{{adminID, false}, {ownerID, true}, {testUserID, true}} {
		raw := call(caller.id, http.MethodGet, agentPath, nil, testHandler.GetAgent, agentParams, http.StatusOK)
		if strings.Contains(raw, marker) != caller.reveal {
			t.Error("agent detail applied the wrong secret visibility")
		}
	}
	req := newRequestAs(adminID, http.MethodGet, "/api/agents", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	list := httptest.NewRecorder()
	testHandler.ListAgents(list, req)
	var agents []AgentResponse
	if list.Code != http.StatusOK || json.Unmarshal(list.Body.Bytes(), &agents) != nil {
		t.Fatal("could not read the full agent list")
	}
	found := false
	for _, agent := range agents {
		if agent.ID == agentID {
			found = true
			if !agent.McpConfigRedacted || strings.Contains(string(agent.McpConfig), marker) {
				t.Error("agent list failed to redact the foreign agent's MCP config")
			}
		}
	}
	if !found {
		t.Error("admin lost access to the agent's list entry")
	}
	raw := call(adminID, http.MethodPut, agentPath, map[string]string{"description": "Updated description"}, testHandler.UpdateAgent, agentParams, http.StatusOK)
	if !strings.Contains(raw, "Updated description") || strings.Contains(raw, marker) {
		t.Error("admin metadata update must succeed and redact the foreign MCP config")
	}
	call(ownerID, http.MethodPut, agentPath, map[string]string{"instructions": "Owner instructions"}, testHandler.UpdateAgent, agentParams, http.StatusOK)
	call(testUserID, http.MethodPut, workspacePath+"/mcp-servers/"+serverID, map[string]string{"name": "execution-access-renamed"}, testHandler.UpdateWorkspaceMcpServer, workspaceParams, http.StatusOK)
	call(testUserID, http.MethodPatch, workspacePath+"/runtime-profiles/"+profileID, map[string]string{"command_name": "owner-codex"}, testHandler.UpdateRuntimeProfile, workspaceParams, http.StatusOK)
}
