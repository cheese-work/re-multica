package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/connectedapps"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestClaimTaskByRuntime_FiltersConnectors(t *testing.T) {
	ctx := t.Context()
	linked := dbfx.Project(t, "linked project")
	other := dbfx.Project(t, "other project")
	f := newRemoteAppsFixture(t, func(cfg *connectedapps.Config) {
		cfg.Connectors = []connectedapps.Connector{
			{Slug: "fixture-source", Name: "Fixture Source", WorkspaceID: testWorkspaceID, RunReadable: true},
			{Slug: "fixture-analytics", Name: "Restricted Fixture", WorkspaceID: testWorkspaceID},
		}
	})
	dbfx.Exec(t, testutil.DeleteTaskByID, f.taskID)
	agent, err := f.h.Queries.GetAgent(ctx, parseUUID(f.agentID))
	if err != nil {
		t.Fatal(err)
	}
	runtimeID := uuidToString(agent.RuntimeID)
	dbfx.Exec(t, "UPDATE agent_runtime SET status = 'online', last_seen_at = now() WHERE id = $1", runtimeID)
	if w := f.putAgentApps(t, testUserID, []map[string]string{
		{"toolkit_slug": "fixture-source", "account_scope": "team", "level": "read"},
		{"toolkit_slug": "fixture-analytics", "account_scope": "team", "level": "read"},
		{"toolkit_slug": "mobbin", "account_scope": "personal", "level": "read"},
	}); w.Code != http.StatusOK {
		t.Fatalf("UpdateAgentApps: %d %s", w.Code, w.Body.String())
	}
	for _, slug := range []string{"fixture-source", "fixture-analytics"} {
		dbfx.Insert(t, "project_resource", testutil.Cols{
			"workspace_id": testWorkspaceID, "project_id": linked, "resource_type": "connector",
			"resource_ref": []byte(`{"slug":"` + slug + `"}`),
		})
	}

	overlay, err := f.h.ConnectedApps.BuildTaskOverlay(ctx, parseUUID(testUserID), agent)
	if err != nil {
		t.Fatal(err)
	}
	apps, err := json.Marshal(overlay.ConnectedApps)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name        string
		project     string
		wantFixture bool
	}{
		{name: "another project", project: other},
		{name: "no project"},
		{name: "linked project", project: linked, wantFixture: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issueID := dbfx.Issue(t, "claim fixture", testutil.Cols{"project_id": linked})
			taskID := dbfx.Task(t, f.agentID, testutil.Cols{
				"runtime_id": runtimeID, "issue_id": issueID,
				"originator_user_id": testUserID, "accountable_user_id": testUserID, "originator_source": "direct_human",
				"runtime_mcp_overlay": []byte(overlay.MCPOverlay), "runtime_connected_apps": apps,
			})
			dbfx.Exec(t, "UPDATE issue SET project_id = NULLIF($1, '')::uuid WHERE id = $2", tc.project, issueID)

			req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil)
			w := testutil.Call(t, f.h.ClaimTaskByRuntime, withURLParam(req, "runtimeId", runtimeID)).Want(http.StatusOK)
			var envelope struct{ Task *AgentTaskResponse }
			w.JSON(&envelope)
			task := envelope.Task
			if task == nil || task.ID != taskID || task.Agent == nil {
				t.Fatalf("claim did not deliver the queued task: %s", w.Body.String())
			}
			servers := decodeServers(t, task.Agent.McpConfig)
			if servers[connectedapps.GatewayServerName] == nil || servers["mobbin"] == nil {
				t.Fatal("the generic gateway and ordinary remote app should be mounted")
			}
			if _, ok := findClaimedApp(task.ConnectedApps, "mobbin"); !ok {
				t.Fatal("the ordinary remote app metadata should be delivered")
			}
			source, found := findClaimedApp(task.ConnectedApps, "fixture-source")
			if found != tc.wantFixture || (servers["fixture-source"] != nil) != tc.wantFixture {
				t.Error("project-scoped connector has incorrect claim visibility")
			}
			if tc.wantFixture && source.ToolkitName != "Fixture Source" {
				t.Error("linked-project control is missing the connector display name")
			}
			raw := w.Body.String()
			if strings.Contains(raw, "fixture-analytics") || strings.Contains(raw, "Restricted Fixture") ||
				(!tc.wantFixture && (strings.Contains(raw, "fixture-source") || strings.Contains(raw, "Fixture Source"))) {
				t.Error("claim exposes a connector outside the run's scope")
			}
		})
	}
}
