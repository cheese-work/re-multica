package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/redis/go-redis/v9"
)

func TestPATWorkspaceLimit(t *testing.T) {
	fx := testutil.New(testPool, testWorkspaceID, testUserID)
	t.Setenv("MULTICA_CONFIG_WRITE_MODE", "enforce")
	var opts RouterOptions
	var cache *auth.PATCache
	if endpoint := os.Getenv("REDIS_TEST_URL"); endpoint != "" {
		cfg, err := redis.ParseURL(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		conn := redis.NewClient(cfg)
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.Ping(t.Context()).Err(); err != nil {
			t.Fatal(err)
		}
		opts.CacheRedis = conn
		cache = auth.NewPATCache(conn)
	}
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, opts)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	token := mintScopedPATDirect(t, testUserID, []string{auth.PATScopeFull}, "")
	mcp := mintScopedPATDirect(t, testUserID, []string{auth.PATScopeMCPRead}, "")
	id, mcpID := workspaceLimitTokenID(t, token), workspaceLimitTokenID(t, mcp)
	change := func(credential, workspace string, undo bool, want int, ids ...string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"workspace_id": workspace, "token_ids": ids, "undo": undo})
		if err != nil {
			t.Fatal(err)
		}
		if status, _ := call(t, server.URL, credential, http.MethodPost, "/api/tokens/workspace-limit", string(body)); status != want {
			t.Fatalf("workspace limit request (undo=%t) status = %d, want %d", undo, status, want)
		}
	}
	assertScope := func(id, want string) {
		t.Helper()
		var scope string
		if err := testPool.QueryRow(t.Context(), "SELECT COALESCE(workspace_id::text, '') FROM personal_access_token WHERE id = $1", id).Scan(&scope); err != nil || scope != want {
			t.Fatalf("scope = %q, want %q, error = %v", scope, want, err)
		}
	}
	otherWorkspace := fx.Workspace(t, "Other workspace", "scope-test-"+uuid.NewString())
	change(testToken, otherWorkspace, false, http.StatusForbidden, id)
	fx.Member(t, otherWorkspace, testUserID, "owner")

	otherUser := fx.User(t, "Other owner", "limit-"+uuid.NewString()+"@example.test")
	foreignToken := mintScopedPATDirect(t, otherUser, []string{auth.PATScopeFull}, "")
	foreignID := workspaceLimitTokenID(t, foreignToken)
	change(testToken, testWorkspaceID, false, http.StatusConflict, id, foreignID)
	assertScope(id, "")
	assertScope(foreignID, "")
	alreadyScoped := mintScopedPATDirect(t, testUserID, []string{auth.PATScopeFull}, testWorkspaceID)
	change(testToken, testWorkspaceID, true, http.StatusConflict, workspaceLimitTokenID(t, alreadyScoped))

	ctx := t.Context()
	client := daemon.NewClient(server.URL)
	client.SetToken(token)
	t.Cleanup(client.CloseIdleConnections)
	if _, err := client.GetWorkspaceRepos(ctx, otherWorkspace); err != nil {
		t.Fatalf("unlimited control: %v", err)
	}
	if cache != nil {
		if cached, ok := cache.GetEntry(ctx, auth.HashToken(token)); !ok || cached.WorkspaceID != "" {
			t.Fatal("expected a warm account-scope cache entry before applying the limit")
		}
	}

	change(token, testWorkspaceID, false, http.StatusForbidden, id)
	change(testToken, testWorkspaceID, false, http.StatusNoContent, id, mcpID)
	assertScope(id, testWorkspaceID)
	assertScope(mcpID, testWorkspaceID)
	change(token, testWorkspaceID, true, http.StatusForbidden, id)
	change(testToken, otherWorkspace, true, http.StatusConflict, id)
	if status, _ := call(t, server.URL, token, http.MethodPost, "/api/cli-token", ""); status != http.StatusForbidden {
		t.Fatalf("session request with the limited token: status = %d", status)
	}
	if status, _ := call(t, server.URL, token, http.MethodPost, "/api/tokens", `{"name":"unused"}`); status != http.StatusForbidden {
		t.Fatalf("token creation with the limited token: status = %d", status)
	}
	workspaces, err := client.ListWorkspaces(ctx)
	if err != nil || len(workspaces) != 1 || workspaces[0].ID != testWorkspaceID {
		t.Fatalf("limited workspace list: count = %d, error = %v", len(workspaces), err)
	}
	if _, err := client.GetWorkspaceRepos(ctx, otherWorkspace); err == nil {
		t.Fatal("limited token accessed a different workspace's repository settings")
	}
	if repos, err := client.GetWorkspaceRepos(ctx, testWorkspaceID); err != nil || repos.WorkspaceID != testWorkspaceID {
		t.Fatalf("workspace repository settings: %v", err)
	}

	daemonID := uuid.NewString()
	fx.Cleanup(t, "DELETE FROM agent_runtime WHERE daemon_id = $1", daemonID)
	registration, err := client.Register(ctx, map[string]any{
		"workspace_id": testWorkspaceID, "daemon_id": daemonID,
		"runtimes": []map[string]string{{"name": "Claude", "type": "claude"}},
	})
	if err != nil || len(registration.Runtimes) != 1 {
		t.Fatalf("register runtime: %v", err)
	}
	runtimeID := registration.Runtimes[0].ID
	if _, err := client.SendHeartbeat(ctx, runtimeID, ""); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	endpoint := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/daemon/ws?runtime_ids=" + runtimeID
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, endpoint, http.Header{"Authorization": {"Bearer " + token}})
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("WebSocket handshake: %v", err)
	}
	defer conn.Close()

	agentID := fx.Agent(t, "Workspace profile agent", runtimeID, testutil.Cols{"runtime_mode": "local"})
	issueID := fx.Issue(t, "Workspace profile task", testutil.Cols{"assignee_type": "agent", "assignee_id": agentID})
	taskID := fx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID, "originator_user_id": testUserID, "accountable_user_id": testUserID})
	taskToken := mintAgentTaskToken(t, agentID, taskID, testUserID)
	change(taskToken, testWorkspaceID, false, http.StatusForbidden, id)
	change(taskToken, testWorkspaceID, true, http.StatusForbidden, id)

	tasks, err := client.ClaimTasks(ctx, daemonID, []string{runtimeID}, 1)
	if err != nil || len(tasks) != 1 || tasks[0].ID != taskID || tasks[0].AuthToken == "" {
		t.Fatalf("claim task: count = %d, error = %v", len(tasks), err)
	}
	change(tasks[0].AuthToken, testWorkspaceID, true, http.StatusForbidden, id)
	if _, err := client.StartTask(ctx, *tasks[0]); err != nil {
		t.Fatalf("start task: %v", err)
	}
	if err := client.CompleteTask(ctx, taskID, "Fixture complete", "", "", "", false, "", ""); err != nil {
		t.Fatalf("complete task: %v", err)
	}
	fx.Exec(t, "UPDATE personal_access_token SET expires_at = now() + interval '1 day' WHERE id = $1", id)
	if renewal, err := client.RenewToken(ctx); err != nil || !renewal.Renewed {
		t.Fatalf("renew profile token in place: %v", err)
	}
	assertScope(id, testWorkspaceID)

	change(testToken, testWorkspaceID, true, http.StatusNoContent, id, mcpID)
	assertScope(id, "")
	assertScope(mcpID, "")
	if _, err := client.GetWorkspaceRepos(ctx, otherWorkspace); err != nil {
		t.Fatalf("workspace access after undo: %v", err)
	}
}

func workspaceLimitTokenID(t *testing.T, token string) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(t.Context(), "SELECT id FROM personal_access_token WHERE token_hash = $1", auth.HashToken(token)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
