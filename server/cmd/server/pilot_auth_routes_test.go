package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"github.com/redis/go-redis/v9"
)

func TestPilotAuthRoutes(t *testing.T) {
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	f.WorkspaceID = f.Workspace(t, "Credential boundary", "credential-boundary-"+uuid.NewString())
	f.Member(t, f.WorkspaceID, f.UserID, "owner")
	issueID := f.Issue(t, "Credential boundary")

	pilotDaemonID, linuxDaemonID := uuid.NewString(), uuid.NewString()
	pilotRuntimeID := f.Runtime(t, "Bound runtime", testutil.Cols{"daemon_id": pilotDaemonID, "pilot_generation": 1})
	linuxRuntimeID := f.Runtime(t, "Linux runtime", testutil.Cols{"daemon_id": linuxDaemonID})
	pilotAgent := f.Agent(t, "Bound agent", pilotRuntimeID)
	linuxAgent := f.Agent(t, "Linux agent", linuxRuntimeID)
	pilotTaskID := f.Task(t, pilotAgent, testutil.Cols{"runtime_id": pilotRuntimeID, "issue_id": issueID, "status": "running"})
	linuxTaskID := f.Task(t, linuxAgent, testutil.Cols{"runtime_id": linuxRuntimeID, "issue_id": issueID, "status": "running"})

	pilotDaemon := insertPilotTestToken(t, f, "mdt_", "daemon_token", pilotRuntimeID, testutil.Cols{"daemon_id": pilotDaemonID, "owner_id": f.UserID})
	linuxDaemon := insertPilotTestToken(t, f, "mdt_", "daemon_token", "", testutil.Cols{"daemon_id": linuxDaemonID, "owner_id": f.UserID})
	pilotTask := insertPilotTestToken(t, f, "mat_", "task_token", pilotRuntimeID, testutil.Cols{"task_id": pilotTaskID, "agent_id": pilotAgent, "user_id": f.UserID})
	linuxTask := insertPilotTestToken(t, f, "mat_", "task_token", "", testutil.Cols{"task_id": linuxTaskID, "agent_id": linuxAgent, "user_id": f.UserID})
	pat := insertPilotTestToken(t, f, "mul_", "personal_access_token", "", testutil.Cols{
		"user_id": f.UserID, "name": "Linux fixture", "token_prefix": "mul_fixture",
	})
	mcpServerID := f.Insert(t, "workspace_mcp_server", testutil.Cols{
		"workspace_id": f.WorkspaceID, "name": "Fixture MCP",
		"config": testutil.Raw(`'{"command":"fixture-mcp","env":{"TOKEN":"fixture-mcp-value"}}'::jsonb`),
	})

	var hookCalls atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hookCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"output":"fixture-hook-result"}`)
	}))
	t.Cleanup(upstream.Close)
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTICA_PLUGIN_SECRET_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	flags := featureflag.NewStaticProvider()
	flags.Set(featureflags.PluginsV1, featureflag.Rule{Default: true})
	var rdb redis.UniversalClient
	if raw := os.Getenv("REDIS_TEST_URL"); raw != "" {
		options, err := redis.ParseURL(raw)
		if err != nil {
			t.Fatal(err)
		}
		rdb = redis.NewClient(options)
		t.Cleanup(func() { _ = rdb.Close() })
	}
	router, h := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, rdb,
		RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	h.PluginService.DevOrigins = []string{upstream.URL}
	h.PluginService.HookClient = upstream.Client()
	installationID := f.Insert(t, "plugin_installation", testutil.Cols{
		"workspace_id": f.WorkspaceID, "plugin_key": "com.example.fixture", "version": "1.0.0",
		"package_version_id": uuid.NewString(),
		"granted_scopes":     testutil.Raw(fmt.Sprintf(`'["net:%s"]'::jsonb`, upstreamURL.Hostname())),
		"manifest": testutil.Raw(fmt.Sprintf(`'{
			"manifest_version":1, "key":"com.example.fixture", "name":"Fixture",
			"version":"1.0.0", "author":{"name":"Fixture"},
			"config":{"broker_credential":{"type":"secret","label":"Fixture credential"}},
			"contributes":{"hooks":[
				{"key":"broker","name":"Broker","description":"Fixture","triggers":["agent"],"transport":{"type":"mcp","url":"%s/mcp"}},
				{"key":"echo","name":"Echo","description":"Fixture","triggers":["agent"],"transport":{"type":"http","url":"%s/hook"}}
			]}}'::jsonb`, upstream.URL, upstream.URL)),
	})
	installation, err := h.Queries.GetPluginInstallation(t.Context(), util.MustParseUUID(installationID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.PluginService.SetConfig(t.Context(), installation, map[string]any{"broker_credential": "fixture-broker-value"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Queries.DeleteWorkspacePluginData(context.Background(), util.MustParseUUID(f.WorkspaceID)); err != nil {
			t.Errorf("cleanup plugin fixture: %v", err)
		}
	})

	// Register a route on the actual daemon subrouter without any purpose
	// configuration. It must inherit the same denial as production routes.
	var daemonRoutes chi.Router
	for _, route := range router.Routes() {
		if route.Pattern == "/api/daemon/*" {
			daemonRoutes, _ = route.SubRoutes.(chi.Router)
		}
	}
	if daemonRoutes == nil {
		t.Fatal("daemon subrouter missing")
	}
	daemonRoutes.Get("/test-new-route", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	call := func(t *testing.T, token, method, path string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := testutil.JSONRequest(method, path, body)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Workspace-ID", f.WorkspaceID)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s %s: status = %d, want %d", method, path, rec.Code, want)
		}
		return rec
	}
	denied := func(t *testing.T, token, method, path string, body any) {
		t.Helper()
		if rec := call(t, token, method, path, body, http.StatusForbidden); !strings.Contains(rec.Body.String(), "credential purpose") {
			t.Errorf("%s %s: request did not stop at credential-purpose check", method, path)
		}
	}

	t.Run("plugin credentials and hooks", func(t *testing.T) {
		pilotPath := "/api/daemon/tasks/" + pilotTaskID
		linuxPath := "/api/daemon/tasks/" + linuxTaskID
		credentialRoute := "/plugin-mcp/plugin:" + installationID + ":broker/credential"
		hook := map[string]string{"installation_id": installationID, "hook_key": "echo"}
		denied(t, pilotDaemon, http.MethodGet, pilotPath+credentialRoute, nil)
		denied(t, pilotDaemon, http.MethodPost, pilotPath+"/plugin-hooks", hook)
		call(t, pilotTask, http.MethodGet, pilotPath+credentialRoute, nil, http.StatusUnauthorized)
		call(t, pilotTask, http.MethodPost, pilotPath+"/plugin-hooks", hook, http.StatusUnauthorized)
		if got := hookCalls.Load(); got != 0 {
			t.Errorf("denied hook made %d upstream calls", got)
		}
		if rec := call(t, linuxDaemon, http.MethodGet, linuxPath+credentialRoute, nil, http.StatusOK); !strings.Contains(rec.Body.String(), "fixture-broker-value") {
			t.Error("Linux control did not resolve the fixture credential")
		}
		if rec := call(t, linuxDaemon, http.MethodPost, linuxPath+"/plugin-hooks", hook, http.StatusOK); !strings.Contains(rec.Body.String(), "fixture-hook-result") {
			t.Errorf("Linux control did not receive the stub result: %s", rec.Body)
		}
		if got := hookCalls.Load(); got != 1 {
			t.Errorf("Linux hook made %d upstream calls, want 1", got)
		}
	})

	t.Run("runtime registration and MCP", func(t *testing.T) {
		registration := func(daemonID string) map[string]any {
			return map[string]any{
				"workspace_id": f.WorkspaceID, "daemon_id": daemonID, "device_name": "fixture",
				"runtimes": []map[string]string{{"type": "claude_code"}},
			}
		}
		denied(t, pilotDaemon, http.MethodPost, "/api/daemon/register", registration(pilotDaemonID))
		denied(t, pilotDaemon, http.MethodPost, "/api/daemon/register", registration(uuid.NewString()))
		if runtimeCount := f.Count(t, "SELECT count(*) FROM agent_runtime WHERE workspace_id = $1", f.WorkspaceID); runtimeCount != 2 {
			t.Errorf("denied registration left %d runtimes, want 2", runtimeCount)
		}
		registeredDaemon := uuid.NewString()
		f.Cleanup(t, "DELETE FROM agent_runtime WHERE workspace_id = $1 AND daemon_id = $2", f.WorkspaceID, registeredDaemon)
		call(t, pat, http.MethodPost, "/api/daemon/register", registration(registeredDaemon), http.StatusOK)

		pilotMCP := "/api/agents/" + pilotAgent + "/mcp-servers"
		linuxMCP := "/api/agents/" + linuxAgent + "/mcp-servers"
		binding := map[string]string{"server_id": mcpServerID}
		denied(t, pilotTask, http.MethodPost, pilotMCP, binding)
		denied(t, pilotTask, http.MethodGet, pilotMCP, nil)
		call(t, pilotDaemon, http.MethodPost, pilotMCP, binding, http.StatusUnauthorized)
		agent := map[string]string{"name": "Created fixture", "runtime_id": linuxRuntimeID}
		denied(t, pilotTask, http.MethodPost, "/api/agents", agent)
		if rec := call(t, pat, http.MethodPost, "/api/agents", agent, http.StatusCreated); rec.Code == http.StatusCreated {
			f.Cleanup(t, "DELETE FROM agent WHERE workspace_id = $1 AND name = $2", f.WorkspaceID, agent["name"])
		}
		call(t, linuxTask, http.MethodGet, linuxMCP, nil, http.StatusOK)
		call(t, pat, http.MethodPost, linuxMCP, binding, http.StatusOK)
		if pilotBindings := f.Count(t, "SELECT count(*) FROM agent_mcp_server WHERE agent_id = $1", pilotAgent); pilotBindings != 0 {
			t.Errorf("denied MCP bind created %d bindings", pilotBindings)
		}
		t.Cleanup(func() { f.Exec(t, "DELETE FROM agent_mcp_server WHERE server_id = $1", mcpServerID) })

		f.Exec(t, "UPDATE agent_task_queue SET status = 'completed' WHERE id = $1", linuxTaskID)
		queued := f.Task(t, linuxAgent, testutil.Cols{
			"runtime_id": linuxRuntimeID, "issue_id": issueID,
			"originator_user_id": f.UserID, "accountable_user_id": f.UserID,
		})
		f.Cleanup(t, "DELETE FROM task_token WHERE task_id = $1", queued)
		claim := "/api/daemon/runtimes/" + linuxRuntimeID + "/tasks/claim"
		denied(t, pilotDaemon, http.MethodPost, claim, nil)
		var status string
		f.QueryRow(t, "SELECT status FROM agent_task_queue WHERE id = $1", queued).Scan(&status)
		if status != "queued" {
			t.Errorf("denied claim changed task status to %s", status)
		}
		if rec := call(t, linuxDaemon, http.MethodPost, claim, nil, http.StatusOK); !strings.Contains(rec.Body.String(), "fixture-mcp-value") {
			t.Error("Linux claim did not return the fixture MCP config")
		}
	})

	t.Run("new route and websocket", func(t *testing.T) {
		denied(t, pilotDaemon, http.MethodGet, "/api/daemon/test-new-route", nil)
		call(t, linuxDaemon, http.MethodGet, "/api/daemon/test-new-route", nil, http.StatusNoContent)
		httpServer := httptest.NewServer(router)
		t.Cleanup(httpServer.Close)
		for _, c := range []struct {
			token, runtimeID string
			want             int
		}{
			{pilotDaemon, pilotRuntimeID, http.StatusForbidden},
			{linuxDaemon, linuxRuntimeID, http.StatusSwitchingProtocols},
		} {
			endpoint := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/api/daemon/ws?runtime_ids=" + c.runtimeID
			header := http.Header{"Authorization": {"Bearer " + c.token}}
			conn, res, err := websocket.DefaultDialer.DialContext(t.Context(), endpoint, header)
			if conn != nil {
				_ = conn.Close()
			}
			if res != nil {
				_ = res.Body.Close()
			}
			if res == nil || res.StatusCode != c.want {
				t.Errorf("WebSocket status = %v, want %d (error %v)", res, c.want, err)
			}
		}
	})

	t.Run("generation rotation", func(t *testing.T) {
		denied(t, pilotDaemon, http.MethodGet, "/api/daemon/workspaces", nil)
		denied(t, pilotTask, http.MethodGet, "/api/agents/"+pilotAgent+"/mcp-servers", nil)
		f.Exec(t, "UPDATE agent_task_queue SET runtime_id = $1 WHERE id = $2", linuxRuntimeID, pilotTaskID)
		call(t, pilotTask, http.MethodGet, "/api/agents/"+pilotAgent+"/mcp-servers", nil, http.StatusUnauthorized)
		f.Exec(t, "UPDATE agent_task_queue SET runtime_id = $1 WHERE id = $2", pilotRuntimeID, pilotTaskID)
		if rdb != nil {
			if _, ok := h.DaemonTokenCache.Get(t.Context(), auth.HashToken(pilotDaemon)); ok {
				t.Error("pilot daemon token entered the standard credential cache")
			}
			if _, ok := h.DaemonTokenCache.Get(t.Context(), auth.HashToken(linuxDaemon)); !ok {
				t.Error("Linux daemon token was not cached")
			}
		}
		f.Exec(t, "UPDATE agent_runtime SET pilot_generation = 2 WHERE id = $1", pilotRuntimeID)
		call(t, pilotDaemon, http.MethodGet, "/api/daemon/workspaces", nil, http.StatusUnauthorized)
		call(t, pilotTask, http.MethodGet, "/api/agents/"+pilotAgent+"/mcp-servers", nil, http.StatusUnauthorized)
		call(t, linuxDaemon, http.MethodGet, "/api/daemon/workspaces", nil, http.StatusOK)
	})
}

func insertPilotTestToken(t *testing.T, f *testutil.Fixture, prefix, table, runtimeID string, cols testutil.Cols) string {
	t.Helper()
	token := prefix + uuid.NewString()
	hash := auth.HashToken(token)
	cols["token_hash"] = hash
	cols["expires_at"] = testutil.Raw("now() + interval '1 hour'")
	if table != "personal_access_token" {
		cols["workspace_id"] = f.WorkspaceID
	}
	if runtimeID != "" {
		cols["purpose"], cols["pilot_runtime_id"], cols["pilot_generation"] = "pilot", runtimeID, 1
	}
	f.InsertNoID(t, table, cols, "token_hash = $1", hash)
	return token
}
