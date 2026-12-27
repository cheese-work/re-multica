package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/agentsecret"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestManagedRepoTokenRequiresAuthorizedRun(t *testing.T) {
	const repo = "https://github.com/example/allowed"
	const other = "https://github.com/example/other"
	const unapproved = "https://github.com/example/unapproved"
	const daemonID = "managed-repo-token-test"

	configureManagedRepoGrantEncryption(t)
	newFakeRepositoryGitHub(t, "example")
	linkGitHubInstallation(t, testWorkspaceID, "example")
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"agent_git_identity_mode":"bot"}'::jsonb WHERE id=$1`, testWorkspaceID)

	member := dbfx.User(t, "Token member", "rc880-member@example.invalid")
	guest := dbfx.User(t, "Token guest", "rc880-guest@example.invalid")
	dbfx.Member(t, testWorkspaceID, member, "member")
	dbfx.Member(t, testWorkspaceID, guest, "guest")
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": repo}, {"url": other}})
	project := dbfx.Project(t, "Token scope")
	for _, url := range []string{repo, unapproved} {
		dbfx.Exec(t, `INSERT INTO project_resource (project_id,workspace_id,resource_type,resource_ref,position)
			VALUES ($1,$2,'github_repo',jsonb_build_object('url',$3::text),0)`, project, testWorkspaceID, url)
	}

	runtimeID := dbfx.Runtime(t, "Token runtime", testutil.Cols{"owner_id": member, "daemon_id": daemonID})
	agentID := dbfx.Agent(t, "Token agent", runtimeID, testutil.Cols{"owner_id": member})
	issueID := dbfx.Issue(t, "Token scope", testutil.Cols{"project_id": project})
	taskID := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id": issueID, "runtime_id": runtimeID, "status": "running",
		"started_at": testutil.Raw("now()"), "originator_user_id": member, "accountable_user_id": member,
	})

	chatID := dbfx.ChatSession(t, agentID, testutil.Cols{"creator_id": member, "project_id": project})
	chatTaskID := dbfx.Task(t, agentID, testutil.Cols{
		"chat_session_id": chatID, "runtime_id": runtimeID, "status": "running",
		"started_at": testutil.Raw("now()"), "originator_user_id": member, "accountable_user_id": member,
	})
	autopilotID := dbfx.Insert(t, "autopilot", testutil.Cols{
		"workspace_id": testWorkspaceID, "title": "Managed credential autopilot",
		"assignee_type": "agent", "assignee_id": agentID, "project_id": project,
		"execution_mode": "run_only", "status": "active",
		"created_by_type": "member", "created_by_id": member,
	})
	runID := dbfx.Insert(t, "autopilot_run", testutil.Cols{
		"autopilot_id": autopilotID, "source": "manual", "status": "running",
	})
	autopilotTaskID := dbfx.Task(t, agentID, testutil.Cols{
		"autopilot_run_id": runID, "runtime_id": runtimeID, "status": "running",
		"started_at": testutil.Raw("now()"), "accountable_user_id": member,
	})
	quickCreateTaskID := dbfx.Task(t, agentID, testutil.Cols{
		"context":    fmt.Sprintf(`{"type":"quick_create","workspace_id":%q,"project_id":%q}`, testWorkspaceID, project),
		"runtime_id": runtimeID, "status": "running", "started_at": testutil.Raw("now()"),
		"originator_user_id": member, "accountable_user_id": member,
	})
	cancelledTaskID := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id": issueID, "runtime_id": runtimeID, "status": "cancelled",
		"originator_user_id": member, "accountable_user_id": member,
	})

	path := "/api/daemon/workspaces/" + testWorkspaceID + "/github/repo-token"
	for _, tc := range []struct {
		name, user string
		body       daemonGitHubRepoTokenRequest
		want       int
	}{
		{"member without run", member, daemonGitHubRepoTokenRequest{RepoURL: repo}, http.StatusForbidden},
		{"owner without run", testUserID, daemonGitHubRepoTokenRequest{RepoURL: repo}, http.StatusForbidden},
		{"approved repo outside run", member, daemonGitHubRepoTokenRequest{RepoURL: other, TaskID: taskID}, http.StatusForbidden},
		{"project attachment without workspace approval", member, daemonGitHubRepoTokenRequest{RepoURL: unapproved, TaskID: taskID}, http.StatusForbidden},
		{"mixed approved and out-of-scope repos", member, daemonGitHubRepoTokenRequest{RepoURLs: []string{repo, other}, TaskID: taskID}, http.StatusForbidden},
		{"guest", guest, daemonGitHubRepoTokenRequest{RepoURL: repo, TaskID: taskID}, http.StatusForbidden},
		{"ownerless daemon", "", daemonGitHubRepoTokenRequest{RepoURL: repo, TaskID: taskID}, http.StatusForbidden},
		{"authorized run", member, daemonGitHubRepoTokenRequest{RepoURL: "https://github.com/Example/Allowed.git", TaskID: taskID}, http.StatusOK},
		{"authorized daemon", "bound-daemon", daemonGitHubRepoTokenRequest{RepoURL: repo, TaskID: taskID}, http.StatusOK},
		{"authorized chat", member, daemonGitHubRepoTokenRequest{RepoURL: repo, TaskID: chatTaskID}, http.StatusOK},
		{"authorized autopilot", member, daemonGitHubRepoTokenRequest{RepoURL: repo, TaskID: autopilotTaskID}, http.StatusOK},
		{"quick-create workspace default", member, daemonGitHubRepoTokenRequest{RepoURL: other, TaskID: quickCreateTaskID}, http.StatusOK},
		{"quick-create target project attachment", member, daemonGitHubRepoTokenRequest{RepoURL: unapproved, TaskID: quickCreateTaskID}, http.StatusForbidden},
		{"cancelled run", member, daemonGitHubRepoTokenRequest{RepoURL: repo, TaskID: cancelledTaskID}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRequest(http.MethodPost, path, tc.body)
			if tc.user == "" {
				r = newDaemonTokenRequest(http.MethodPost, path, tc.body, testWorkspaceID, daemonID)
				r = r.WithContext(middleware.WithDaemonTokenOwnerID(r.Context(), ""))
			} else if tc.user == "bound-daemon" {
				r = newDaemonTokenRequest(http.MethodPost, path, tc.body, testWorkspaceID, daemonID)
				r = r.WithContext(middleware.WithDaemonTokenOwnerID(r.Context(), member))
			} else {
				r.Header.Set("X-User-ID", tc.user)
			}
			w := httptest.NewRecorder()
			testHandler.IssueDaemonGitHubRepoToken(w, withURLParam(r, "workspaceId", testWorkspaceID))
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
			if tc.want == http.StatusOK {
				var grant daemonGitHubRepoTokenResponse
				if err := json.Unmarshal(w.Body.Bytes(), &grant); err != nil || !grant.Managed || grant.Token != fakeRepositoryToken {
					t.Fatal("authorized run did not receive its fixture token")
				}
			}
		})
	}
}

func configureManagedRepoGrantEncryption(t *testing.T) {
	t.Helper()
	previous := testHandler.AgentSecrets
	codec, err := agentsecret.NewStaticCodec(map[uint32][]byte{1: bytes.Repeat([]byte{0x32}, 32)}, true)
	if err != nil {
		t.Fatal(err)
	}
	testHandler.AgentSecrets = codec
	t.Cleanup(func() { testHandler.AgentSecrets = previous })
	dbfx.Cleanup(t, "DELETE FROM managed_github_grant WHERE workspace_id=$1", testWorkspaceID)
}
