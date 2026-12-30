package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestDaemonAppScopePolicySingleRepoProject(t *testing.T) {
	const (
		appURL     = "https://github.com/acme/xy002-prod-one"
		policyURL  = "https://github.com/config-owner/policy"
		sourcePath = "/repos/config-owner/policy/contents/guard.json"
		policy     = `{"version":1,"repository_allowlist":{"acme":["xy002-prod-one"]}}`
		daemonID   = "app-scope-policy-fixture"
	)
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": appURL}, {"url": policyURL}})
	project := dbfx.Project(t, "Only the app repository")
	dbfx.Exec(t, `INSERT INTO project_resource (project_id,workspace_id,resource_type,resource_ref,position)
		VALUES ($1,$2,'github_repo',jsonb_build_object('url',$3::text),0)`, project, testWorkspaceID, appURL)
	runtime := dbfx.Runtime(t, "App policy runtime", testutil.Cols{"owner_id": testUserID, "daemon_id": daemonID})
	agent := dbfx.Agent(t, "App policy agent", runtime, testutil.Cols{"owner_id": testUserID})
	issue := dbfx.Issue(t, "App policy task", testutil.Cols{"project_id": project})
	taskID := dbfx.Task(t, agent, testutil.Cols{
		"issue_id": issue, "runtime_id": runtime, "originator_user_id": testUserID, "accountable_user_id": testUserID,
	})
	claimAndStartManagedRepoTestTask(t, agent, runtime, taskID)

	installation := linkGitHubInstallation(t, testWorkspaceID, "config-owner")
	pem, _ := generateTestRSAKeyPEM(t)
	t.Setenv("GITHUB_APP_ID", "11111")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", string(pem))
	t.Setenv(appScopeSourceEnv, strings.TrimPrefix(sourcePath, "/")+"?ref=main")
	var unavailable atomic.Bool
	var mints, revocations atomic.Int32
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", installation):
			mints.Add(1)
			var params struct {
				Repositories []string          `json:"repositories"`
				Permissions  map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&params); err != nil ||
				!reflect.DeepEqual(params.Repositories, []string{"policy"}) ||
				!reflect.DeepEqual(params.Permissions, map[string]string{"contents": "read", "metadata": "read"}) {
				t.Errorf("unexpected installation token request: %+v, %v", params, err)
				http.Error(w, "invalid grant", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"policy-credential","permissions":{"contents":"read","metadata":"read"},"repositories":[{"name":"policy","owner":{"login":"config-owner"}}]}`)
		case r.Method == http.MethodGet && r.URL.Path == sourcePath:
			if unavailable.Load() || r.URL.RawQuery != "ref=main" ||
				r.Header.Get("Accept") != "application/vnd.github.raw+json" ||
				r.Header.Get("Authorization") != "Bearer policy-credential" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, policy)
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token" &&
			r.Header.Get("Authorization") == "Bearer policy-credential":
			revocations.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	previous := githubAPIBase
	githubAPIBase = github.URL
	t.Cleanup(func() { githubAPIBase = previous })

	boundRequest := func(method, path string, body any) *http.Request {
		r := newDaemonTokenRequest(method, path, body, testWorkspaceID, daemonID)
		r = r.WithContext(middleware.WithDaemonTokenOwnerID(r.Context(), testUserID))
		return withURLParam(r, "workspaceId", testWorkspaceID)
	}
	tokenReq := boundRequest(http.MethodPost, "/repo-token", daemonGitHubRepoTokenRequest{RepoURL: policyURL, TaskID: taskID})
	w := httptest.NewRecorder()
	testHandler.IssueDaemonGitHubRepoToken(w, tokenReq)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "outside the authorized run scope") || mints.Load() != 0 {
		t.Fatalf("the ordinary token route must refuse the policy repository: %d %s", w.Code, w.Body)
	}

	readPolicy := func(query string) *httptest.ResponseRecorder {
		req := boundRequest(http.MethodGet, "/app-scope-policy"+query, nil)
		w := httptest.NewRecorder()
		testHandler.GetDaemonAppScopePolicy(w, req)
		return w
	}
	if w := readPolicy(""); w.Code != http.StatusForbidden || mints.Load() != 0 {
		t.Fatalf("policy read without a run: %d %s", w.Code, w.Body)
	}
	query := "?task_id=" + taskID
	if w := readPolicy(query + "&source=repos/other/repo/contents/private.json"); w.Code != http.StatusOK ||
		strings.TrimSpace(w.Body.String()) != policy || revocations.Load() != 1 {
		t.Fatalf("policy read did not return only the configured policy: %d %s", w.Code, w.Body)
	}
	unavailable.Store(true)
	if w := readPolicy(query); w.Code != http.StatusBadGateway || revocations.Load() != 2 {
		t.Fatalf("unreadable policy must fail and revoke its credential: %d %s", w.Code, w.Body)
	}
}
