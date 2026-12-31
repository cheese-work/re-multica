package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestRepositoryCheckout(t *testing.T) {
	const url = "https://github.com/paperkite/wing"
	p := dbfx.Project(t, "Wing")
	resource := dbfx.Insert(t, "project_resource", testutil.Cols{"workspace_id": testWorkspaceID, "project_id": p, "resource_type": "github_repo", "resource_ref": `{"url":"https://github.com/paperkite/wing"}`, "position": 0})
	check := func(project string, code int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		testHandler.RepositoryCheckout(w, withURLParams(newRequest("GET", "/", nil), "id", project, "resourceId", resource))
		if w.Code != code || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("want %d %s, got %d %s", code, want, w.Code, w.Body.String())
		}
	}
	check(p, 200, "workspace")
	check(dbfx.Project(t, "Independent"), 404, "not found")
	ws, err := testHandler.Queries.GetWorkspace(t.Context(), parseUUID(testWorkspaceID))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "current")
	issue := dbfx.Issue(t, "Import Wing", testutil.Cols{"project_id": p})
	comment := dbfx.Comment(t, issue, "Import repository")
	agent := dbfx.Agent(t, "Request", testRuntimeID)
	task := dbfx.Task(t, agent, testutil.Cols{"runtime_id": testRuntimeID, "issue_id": issue, "originator_user_id": testUserID, "accountable_user_id": testUserID, "trigger_comment_id": comment})
	dbfx.Insert(t, "agent_config_proposal", testutil.Cols{"workspace_id": testWorkspaceID, "requester_agent_id": agent, "task_id": task,
		"source_kind": "comment", "source_id": comment, "reason": "Import", "request_key": "wing", "input_digest": "digest", "before_hash": sha256Hex(string(ws.Repos)), "operation": workspaceRepoAddOperation, "expires_at": time.Now().Add(time.Hour), "approval_generation": "current", "changes": `[{"url":"` + url + `"}]`})
	check(p, 200, "pending")
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "later")
	check(p, 200, "workspace")
	dbfx.Exec(t, "UPDATE workspace SET repos=$1 WHERE id=$2", `[{"url":"`+url+`"}]`, testWorkspaceID)
	defer dbfx.Exec(t, "UPDATE workspace SET repos=$1 WHERE id=$2", ws.Repos, testWorkspaceID)
	pem, _ := generateTestRSAKeyPEM(t)
	t.Setenv("GITHUB_APP_ID", "111")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", string(pem))
	check(p, 200, "github")
	linkGitHubInstallation(t, testWorkspaceID, "paperkite")
	calls := make(chan string, 4)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Method
		switch r.Method {
		case "POST":
			var body struct {
				Permissions  map[string]string
				Repositories []string
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Repositories) != 1 || body.Repositories[0] != "wing" || len(body.Permissions) != 2 || body.Permissions["contents"] != "read" || body.Permissions["metadata"] != "read" {
				t.Error("incorrect scope")
			}
			w.WriteHeader(201)
			w.Write([]byte(`{"token":"test-scope","permissions":{"contents":"read","metadata":"read"},"repositories":[{"name":"wing","owner":{"login":"paperkite"}}]}`))
		case "GET":
			if r.URL.RequestURI() != "/repos/paperkite/wing/commits?per_page=1" {
				t.Error("incorrect repository")
			}
			w.Write([]byte(`[{"sha":"abc"}]`))
		case "DELETE":
			w.WriteHeader(204)
		}
	}))
	defer github.Close()
	original := githubAPIBase
	githubAPIBase = github.URL
	defer func() { githubAPIBase = original }()
	check(p, 200, "readable")
	if len(calls) != 3 || <-calls != "POST" || <-calls != "GET" || <-calls != "DELETE" {
		t.Fatal("expected single read followed by revocation")
	}
}
