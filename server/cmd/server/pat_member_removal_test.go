package main

import (
	"context"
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
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/redis/go-redis/v9"
)

func TestWorkspaceMemberRemovalRevokesScopedPAT(t *testing.T) {
	fx := testutil.New(testPool, testWorkspaceID, testUserID)
	slug := "pat-removal-" + uuid.NewString()
	workspace := fx.Workspace(t, "Departure workspace", slug)
	otherSlug := "pat-control-" + uuid.NewString()
	otherWorkspace := fx.Workspace(t, "Control workspace", otherSlug)
	fx.Member(t, workspace, testUserID, "owner")
	email := uuid.NewString() + "@example.test"
	user := fx.User(t, "Departing member", email)
	session, err := generateTestJWT(user, email, "Departing member")
	if err != nil {
		t.Fatal(err)
	}
	member := fx.Member(t, workspace, user, "member")
	fx.Member(t, otherWorkspace, user, "owner")

	var opts RouterOptions
	if endpoint := os.Getenv("REDIS_TEST_URL"); endpoint != "" {
		cfg, err := redis.ParseURL(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		client := redis.NewClient(cfg)
		t.Cleanup(func() { _ = client.Close() })
		if err := client.Ping(t.Context()).Err(); err != nil {
			t.Fatal(err)
		}
		opts.CacheRedis = client
	}
	hub := realtime.NewHub()
	router, _ := NewRouterWithOptions(testPool, hub, events.New(), analytics.NoopClient{}, nil, opts)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	scopes := []string{auth.PATScopeFull}
	unlimited := mintScopedPATDirect(t, user, scopes, "")
	limited := mintScopedPATDirect(t, user, scopes, workspace)
	otherLimited := mintScopedPATDirect(t, user, scopes, otherWorkspace)
	do := func(token, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	probe := func(label, token, workspace, slug, runtime string, allow bool, revoked bool) {
		t.Helper()
		rest := do(token, http.MethodGet, "/api/workspaces/"+workspace, "")
		daemon := do(token, http.MethodGet, "/api/daemon/workspaces/"+workspace+"/repos", "")
		mcp := do(token, http.MethodPost, "/w/"+slug+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_issues","arguments":{}}}`)
		mcpAllowed := false
		if mcp.Code == http.StatusOK {
			var reply struct {
				Result *struct{ IsError bool }
			}
			if err := json.Unmarshal(mcp.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			mcpAllowed = reply.Result != nil && !reply.Result.IsError
		}
		conn, response, err := websocket.DefaultDialer.DialContext(t.Context(),
			"ws"+strings.TrimPrefix(server.URL, "http")+"/api/daemon/ws?runtime_ids="+runtime,
			http.Header{"Authorization": {"Bearer " + token}})
		wsStatus := 0
		if response != nil {
			wsStatus = response.StatusCode
			_ = response.Body.Close()
		}
		if conn != nil {
			_ = conn.Close()
		}
		t.Logf("%s: REST=%d daemon=%d MCP=%d (tool success=%t) WebSocket=%d", label, rest.Code, daemon.Code, mcp.Code, mcpAllowed, wsStatus)
		if (rest.Code == http.StatusOK) != allow || (daemon.Code == http.StatusOK) != allow || mcpAllowed != allow || (err == nil) != allow {
			t.Errorf("%s: expected access=%t, WebSocket error=%v, REST=%s, daemon=%s, MCP=%s", label, allow, err, rest.Body.String(), daemon.Body.String(), mcp.Body.String())
		}
		if !allow && ((rest.Code != 401 && rest.Code != 403 && rest.Code != 404) ||
			(daemon.Code != 401 && daemon.Code != 403 && daemon.Code != 404) ||
			(mcp.Code != 401 && mcp.Code != 403 && mcp.Code != 404 && mcp.Code != 200) ||
			(wsStatus != 401 && wsStatus != 403 && wsStatus != 404)) {
			t.Errorf("%s: expected authorization denial on each surface", label)
		}
		if revoked && (rest.Code != 401 || daemon.Code != 401 || mcp.Code != 401 || wsStatus != 401) {
			t.Errorf("%s: expected revoked credential on each surface", label)
		}
	}
	fx.WorkspaceID = workspace
	runtime := fx.Runtime(t, "Claude", testutil.Cols{"owner_id": user})
	fx.WorkspaceID = otherWorkspace
	otherRuntime := fx.Runtime(t, "Claude", testutil.Cols{"owner_id": user})

	probe("before removal, unlimited", unlimited, workspace, slug, runtime, true, false)
	probe("before removal, limited", limited, workspace, slug, runtime, true, false)
	if opts.CacheRedis != nil {
		cache := auth.NewPATCache(opts.CacheRedis)
		for _, token := range []string{unlimited, limited} {
			if _, ok := cache.GetEntry(t.Context(), auth.HashToken(token)); !ok {
				t.Fatal("expected warm PAT cache")
			}
		}
		if !auth.NewMembershipCache(opts.CacheRedis).Get(t.Context(), user, workspace) {
			t.Fatal("expected warm workspace membership cache")
		}
	}

	memberPath := "/api/workspaces/" + workspace + "/members/" + member
	t.Run("failed commit preserves membership and token", func(t *testing.T) {
		// Fail at commit, after both deletes have run.
		if err := testutil.ExecDDL(t.Context(), testPool, `
			CREATE FUNCTION rc1624_fail_removal() RETURNS trigger LANGUAGE plpgsql
			AS $$ BEGIN RAISE EXCEPTION 'fixture commit failure'; END $$;
			CREATE CONSTRAINT TRIGGER rc1624_fail_removal AFTER DELETE ON member
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.id = '`+member+`')
			EXECUTE FUNCTION rc1624_fail_removal()`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := testutil.ExecDDL(context.Background(), testPool, `
				DROP TRIGGER rc1624_fail_removal ON member;
				DROP FUNCTION rc1624_fail_removal()`); err != nil {
				t.Error(err)
			}
		})

		rec := do(testToken, http.MethodDelete, memberPath, "")
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("remove with failed commit: %d %s", rec.Code, rec.Body.String())
		}
		if opts.CacheRedis != nil {
			if _, ok := auth.NewPATCache(opts.CacheRedis).GetEntry(t.Context(), auth.HashToken(limited)); !ok {
				t.Fatal("failed removal invalidated the PAT cache")
			}
		}
		if count := fx.Count(t, "SELECT count(*) FROM personal_access_token WHERE token_hash = $1 AND NOT revoked", auth.HashToken(limited)); count != 1 {
			t.Fatal("failed removal revoked the PAT")
		}
		if rec := do(limited, http.MethodGet, "/api/workspaces/"+workspace, ""); rec.Code != http.StatusOK {
			t.Fatalf("access after failed removal: %d %s", rec.Code, rec.Body.String())
		}
	})
	rec := do(testToken, http.MethodDelete, memberPath, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("remove member: %d %s", rec.Code, rec.Body.String())
	}
	probe("removed workspace, unlimited", unlimited, workspace, slug, runtime, false, false)
	probe("removed workspace, limited", limited, workspace, slug, runtime, false, true)
	probe("other workspace, unlimited", unlimited, otherWorkspace, otherSlug, otherRuntime, true, false)
	probe("other workspace, limited to removed", limited, otherWorkspace, otherSlug, otherRuntime, false, true)
	probe("other workspace, limited to other", otherLimited, otherWorkspace, otherSlug, otherRuntime, true, false)

	issueToken := func() *httptest.ResponseRecorder {
		return do(session, http.MethodPost, "/api/tokens", `{"name":"Departure fixture","workspace_id":"`+workspace+`"}`)
	}
	if rec := issueToken(); rec.Code != http.StatusForbidden {
		t.Fatalf("scoped issuance after removal: %d", rec.Code)
	}
	readded := fx.Member(t, workspace, user, "member")
	probe("re-added, unlimited", unlimited, workspace, slug, runtime, true, false)
	probe("re-added, old limited", limited, workspace, slug, runtime, false, true)

	issued := issueToken()
	if issued.Code != http.StatusCreated {
		t.Fatalf("scoped issuance after re-add: %d %s", issued.Code, issued.Body.String())
	}
	var newPAT struct{ Token string }
	if err := json.Unmarshal(issued.Body.Bytes(), &newPAT); err != nil || newPAT.Token == "" {
		t.Fatalf("decode issued PAT: %v", err)
	}
	fx.Cleanup(t, "DELETE FROM personal_access_token WHERE token_hash = $1", auth.HashToken(newPAT.Token))
	probe("re-added, fresh limited", newPAT.Token, workspace, slug, runtime, true, false)

	fx.WorkspaceID = workspace
	project := fx.Project(t, "Guest project")
	rec = do(testToken, http.MethodPatch, "/api/workspaces/"+workspace+"/members/"+readded,
		`{"role":"guest","project_ids":["`+project+`"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("demote member: %d %s", rec.Code, rec.Body.String())
	}
	if count := fx.Count(t, "SELECT count(*) FROM personal_access_token WHERE token_hash = $1 AND NOT revoked", auth.HashToken(newPAT.Token)); count != 1 {
		t.Fatal("guest demotion revoked the workspace PAT")
	}
	rec = do(session, http.MethodPost, "/api/workspaces/"+workspace+"/leave", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("leave workspace: %d %s", rec.Code, rec.Body.String())
	}
	probe("left workspace, limited", newPAT.Token, workspace, slug, runtime, false, true)
}
