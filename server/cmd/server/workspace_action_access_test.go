package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/realtime"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func TestWorkspaceActionAccess(t *testing.T) {
	f := dbfx.New(testPool, "", "")
	f.WorkspaceID = f.Workspace(t, "Workspace actions", "workspace-actions-"+uuid.NewString())
	email := uuid.NewString() + "@example.test"
	f.UserID = f.User(t, "Workspace actor", email)
	f.Member(t, f.WorkspaceID, f.UserID, "owner")
	runtimeID := f.Runtime(t, "Workspace actions")
	leaderID := f.Agent(t, "Leader", runtimeID)
	squadID := f.Squad(t, "Existing squad", leaderID)
	f.SquadMember(t, squadID, "agent", leaderID)
	taskID := f.Task(t, leaderID, dbfx.Cols{"runtime_id": runtimeID, "originator_user_id": f.UserID, "accountable_user_id": f.UserID})
	task := "mat_" + uuid.NewString()
	f.InsertNoID(t, "task_token", dbfx.Cols{
		"token_hash": auth.HashToken(task), "task_id": taskID, "agent_id": leaderID,
		"workspace_id": f.WorkspaceID, "user_id": f.UserID,
		"expires_at": dbfx.Raw("now() + interval '1 hour'"),
	}, "token_hash = $1", auth.HashToken(task))
	jwt, err := generateTestJWT(f.UserID, email, "Workspace actor")
	if err != nil {
		t.Fatal(err)
	}
	var callbackURL atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth_configs"):
			w.Write([]byte(`{"items":[{"id":"ac_test","toolkit":{"slug":"notion"},"status":"ENABLED"}]}`))
		case strings.HasSuffix(r.URL.Path, "/connected_accounts/link"):
			var req struct {
				CallbackURL string `json:"callback_url"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			callbackURL.Store(req.CallbackURL)
			w.Write([]byte(`{"redirect_url":"https://connect.example.test/start"}`))
		case strings.HasSuffix(r.URL.Path, "/connected_accounts"):
			fmt.Fprintf(w, `{"items":[{"id":"ca_test","user_id":%q,"auth_config":{"id":"ac_test"}}]}`, f.UserID)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	t.Setenv("COMPOSIO_API_KEY", "test")
	t.Setenv("COMPOSIO_STATE_SECRET", "workspace-action-test-state-secret")
	t.Setenv("COMPOSIO_BASE_URL", upstream.URL)
	t.Setenv("COMPOSIO_CALLBACK_BASE_URL", "https://multica.example.test")
	flags := featureflag.NewStaticProvider()
	flags.Set(featureflags.ComposioMCPApps, featureflag.Rule{Default: true})
	flags.Set(featureflags.LocalSearchIndex, featureflag.Rule{Default: true})
	flags.Set(featureflags.WorkspaceOnboarding, featureflag.Rule{Default: true})
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil,
		RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	call := func(t *testing.T, method, path, token string, body any, want int) *dbfx.Response {
		t.Helper()
		req := dbfx.JSONRequest(method, path, body)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Workspace-ID", f.WorkspaceID)
		return dbfx.Call(t, router.ServeHTTP, req).Want(want)
	}
	for _, role := range []string{"member", "guest", "owner", "admin"} {
		f.Exec(t, "UPDATE member SET role = $1 WHERE workspace_id = $2 AND user_id = $3", role, f.WorkspaceID, f.UserID)
		var manifest handler.SearchIndexManifestResponse
		if role == "owner" || role == "admin" {
			call(t, "GET", "/api/search-index/manifest", jwt, nil, 200).JSON(&manifest)
		}
		for _, action := range []struct {
			method        string
			path          string
			body          any
			managerStatus int
		}{
			{"POST", "/api/agents", map[string]any{"name": "Agent " + role, "runtime_id": runtimeID}, 201},
			{"POST", "/api/agents/mika", map[string]any{"runtime_id": runtimeID, "language": "en"}, 201},
			{"POST", "/api/agent-builder/sessions", map[string]any{"runtime_id": runtimeID}, 201},
			{"POST", "/api/squads", map[string]any{"name": "Squad " + role, "leader_id": leaderID}, 201},
			{"GET", "/api/squads/" + squadID + "/export-preview", nil, 200},
			{"POST", "/api/squads/" + squadID + "/export", nil, 200},
			{"GET", "/api/search-index/manifest", nil, 200},
			{"GET", "/api/search-index/snapshot", nil, 200},
			{"POST", "/api/search-index/changes", map[string]any{"cursor": manifest.Cursor}, 200},
			{"POST", "/api/apps/personal/connect", map[string]any{"toolkit_slug": "notion"}, 200},
			{"POST", "/api/integrations/composio/connect/init", map[string]any{"toolkit_slug": "notion"}, 200},
		} {
			t.Run(role+"/"+action.path, func(t *testing.T) {
				want := http.StatusForbidden
				if role == "owner" || role == "admin" {
					want = action.managerStatus
					if role == "admin" && action.path == "/api/agents/mika" {
						want = http.StatusOK
					}
				}
				call(t, action.method, action.path, jwt, action.body, want)
			})
			if role == "owner" {
				t.Run("task/"+action.path, func(t *testing.T) {
					call(t, action.method, action.path, task, action.body, http.StatusForbidden)
				})
			}
		}
		t.Run(role+"/token", func(t *testing.T) {
			want := http.StatusCreated
			if role == "guest" {
				want = http.StatusForbidden
			}
			call(t, "POST", "/api/tokens", jwt, map[string]any{"name": "Token " + role}, want)
		})
	}
	call(t, "POST", "/api/tokens", task, map[string]any{"name": "Task token"}, http.StatusForbidden)
	path := "/api/workspaces/" + f.WorkspaceID + "/setup-manifest"
	call(t, "GET", path, jwt, nil, http.StatusForbidden)
	f.Exec(t, "UPDATE member SET role = 'owner' WHERE workspace_id = $1 AND user_id = $2", f.WorkspaceID, f.UserID)
	call(t, "GET", path, jwt, nil, http.StatusOK)
	call(t, "GET", path, task, nil, http.StatusForbidden)

	app := map[string]any{"toolkit_slug": "notion"}
	call(t, "POST", "/api/integrations/composio/connect/init", jwt, app, http.StatusOK)
	signedCallback, _ := callbackURL.Load().(string)
	callback, err := url.Parse(signedCallback)
	if err != nil || callback.Query().Get("state") == "" {
		t.Fatalf("missing callback state: %v", err)
	}
	query := callback.Query()
	query.Set("status", "success")
	query.Set("connected_account_id", "ca_test")
	callback.RawQuery = query.Encode()
	complete := func() {
		t.Helper()
		req := httptest.NewRequest("GET", callback.RequestURI(), nil)
		dbfx.Call(t, router.ServeHTTP, req).Want(http.StatusFound)
	}

	f.Exec(t, "UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2", f.WorkspaceID, f.UserID)
	complete()
	if n := f.Count(t, "SELECT count(*) FROM user_composio_connection WHERE user_id = $1", f.UserID); n != 0 {
		t.Fatalf("callback after demotion stored %d connections", n)
	}
	f.Exec(t, "UPDATE member SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2", f.WorkspaceID, f.UserID)
	complete()
	if n := f.Count(t, "SELECT count(*) FROM user_composio_connection WHERE user_id = $1 AND workspace_id = $2", f.UserID, f.WorkspaceID); n != 1 {
		t.Fatalf("authorized callback stored %d workspace connections", n)
	}
	f.Cleanup(t, "DELETE FROM user_composio_connection WHERE user_id = $1", f.UserID)

	f.Exec(t, "UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2", f.WorkspaceID, f.UserID)
	call(t, "GET", "/api/issues/search?q=workspace", jwt, nil, http.StatusOK)
	call(t, "POST", "/api/agents/mika", jwt, map[string]any{"runtime_id": runtimeID, "language": "en"}, http.StatusOK)
	guestWorkspace := f.Workspace(t, "Guest membership", "guest-membership-"+uuid.NewString())
	f.Member(t, guestWorkspace, f.UserID, "guest")
	call(t, "POST", "/api/tokens", jwt, map[string]any{"name": "Mixed membership"}, http.StatusCreated)

	f.Exec(t, "DELETE FROM member WHERE user_id = $1", f.UserID)
	call(t, "POST", "/api/tokens", jwt, map[string]any{"name": "No memberships yet"}, http.StatusCreated)
}
