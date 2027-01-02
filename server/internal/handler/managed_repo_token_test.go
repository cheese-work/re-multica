package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/agentsecret"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestManagedRepoTokenRequiresAuthorizedRun(t *testing.T) {
	const repo = "https://github.com/example/allowed"
	const other = "https://github.com/example/other"
	const unapproved = "https://github.com/example/unapproved"
	const daemonID = "managed-repo-token-test"

	configureManagedRepoGrantEncryption(t)
	fake := newFakeRepositoryGitHub(t, "example")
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
		"issue_id": issueID, "runtime_id": runtimeID, "originator_user_id": member, "accountable_user_id": member,
	})
	claimAndStartManagedRepoTestTask(t, agentID, runtimeID, taskID)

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
	assertFixtureToken := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		var grant daemonGitHubRepoTokenResponse
		if err := json.Unmarshal(w.Body.Bytes(), &grant); err != nil || !grant.Managed || grant.Token != fakeRepositoryToken {
			t.Fatal("authorized run did not receive its fixture token")
		}
	}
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
				assertFixtureToken(t, w)
			}
		})
	}
	var notices int
	dbfx.QueryRow(t, `SELECT count(*) FROM comment WHERE issue_id=$1 AND author_type='system'
		AND content LIKE '%example/other%' AND content LIKE '%Token scope%' AND content LIKE '%Resources%'`, issueID).Scan(&notices)
	if notices != 1 {
		t.Fatalf("repository scope denials wrote %d notices, want one", notices)
	}
	t.Run("read admission preserves scope and write access", func(t *testing.T) {
		t.Setenv("GITHUB_API_HEADROOM_FLOOR", "500")
		_, key := generateTestRSAKeyPEM(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/access_tokens"):
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, `{"token":"quota-fixture"}`)
			case r.URL.Path == "/rate_limit":
				fmt.Fprintf(w, `{"resources":{"core":{"limit":6000,"remaining":900,"reset":%d},"graphql":{"limit":5000,"remaining":400,"reset":%d}}}`,
					time.Now().Add(90*time.Second).Unix(), time.Now().Add(90*time.Second).Unix())
			default:
				t.Errorf("unexpected quota request %s", r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		old := testHandler.PRRefresh
		testHandler.PRRefresh = ghsnapshot.NewManager(ghsnapshot.NewClient("424242", key, srv.URL, srv.Client()), testHandler.Queries, testPool, nil)
		defer func() { testHandler.PRRefresh = old }()
		fake.mu.Lock()
		before := len(fake.paths)
		fake.mu.Unlock()
		for _, tc := range []struct {
			bucket, repo string
			want         int
		}{
			{"graphql", other, http.StatusForbidden},
			{"graphql", repo, http.StatusTooManyRequests},
			{"core", repo, http.StatusNoContent},
			{"mixed", repo, http.StatusTooManyRequests},
			{"", repo, http.StatusOK},
		} {
			r := newRequest(http.MethodPost, path, daemonGitHubRepoTokenRequest{RepoURL: tc.repo, TaskID: taskID})
			r.Header.Set("X-User-ID", member)
			req := withURLParams(r, "workspaceId", testWorkspaceID, "quotaBucket", tc.bucket)
			w := httptest.NewRecorder()
			if tc.bucket == "" {
				testHandler.IssueDaemonGitHubRepoToken(w, req)
			} else {
				testHandler.AdmitDaemonGitHubRepoRead(w, req)
			}
			if w.Code != tc.want || (tc.want == http.StatusTooManyRequests && w.Header().Get("Retry-After") == "") {
				t.Fatalf("bucket=%q, repo=%q, status=%d, want=%d, body=%s", tc.bucket, tc.repo, w.Code, tc.want, w.Body)
			}
			if tc.want == http.StatusOK {
				assertFixtureToken(t, w)
			}
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		mints := 0
		for _, path := range fake.paths[before:] {
			if strings.HasSuffix(path, "/access_tokens") {
				mints++
			}
		}
		if mints != 1 {
			t.Fatalf("grant mint calls = %d, want the write only", mints)
		}
	})

	requestAsMember := func(taskID, repoURL string) *httptest.ResponseRecorder {
		r := newRequest(http.MethodPost, path, daemonGitHubRepoTokenRequest{RepoURL: repoURL, TaskID: taskID})
		r.Header.Set("X-User-ID", member)
		w := httptest.NewRecorder()
		testHandler.IssueDaemonGitHubRepoToken(w, withURLParam(r, "workspaceId", testWorkspaceID))
		return w
	}
	assertRefusedBeforeMint := func(t *testing.T, taskID, repoURL string) {
		t.Helper()
		fake.mu.Lock()
		before := len(fake.requests)
		fake.mu.Unlock()

		w := requestAsMember(taskID, repoURL)

		fake.mu.Lock()
		requests := len(fake.requests) - before
		fake.mu.Unlock()
		if w.Code != http.StatusForbidden || requests != 0 || bytes.Contains(w.Body.Bytes(), []byte(fakeRepositoryToken)) {
			t.Fatalf("repository credential request: HTTP %d, upstream calls %d, want HTTP 403 and no mint", w.Code, requests)
		}
	}
	t.Run("issue moved after claim", func(t *testing.T) {
		destination := dbfx.Project(t, "Token scope destination")
		dbfx.Exec(t, `INSERT INTO project_resource (project_id,workspace_id,resource_type,resource_ref,position)
			VALUES ($1,$2,'github_repo',jsonb_build_object('url',$3::text),0)`, destination, testWorkspaceID, other)
		dbfx.Cleanup(t, "DELETE FROM project_resource WHERE project_id=$1", destination)
		dbfx.Exec(t, "UPDATE issue SET project_id=$2 WHERE id=$1", issueID, destination)
		t.Cleanup(func() { dbfx.Exec(t, "UPDATE issue SET project_id=$2 WHERE id=$1", issueID, project) })
		assertRefusedBeforeMint(t, taskID, other)
	})
	t.Run("projectless claim", func(t *testing.T) {
		projectlessIssue := dbfx.Issue(t, "Workspace token scope")
		projectlessTask := dbfx.Task(t, agentID, testutil.Cols{
			"issue_id": projectlessIssue, "runtime_id": runtimeID, "originator_user_id": member, "accountable_user_id": member,
		})
		claimAndStartManagedRepoTestTask(t, agentID, runtimeID, projectlessTask)
		t.Run("workspace repo", func(t *testing.T) {
			w := requestAsMember(projectlessTask, repo)
			if w.Code != http.StatusOK {
				t.Fatalf("projectless claim: HTTP %d, want HTTP 200", w.Code)
			}
			assertFixtureToken(t, w)
		})
		t.Run("project added later", func(t *testing.T) {
			dbfx.Exec(t, "UPDATE issue SET project_id=$2 WHERE id=$1", projectlessIssue, project)
			assertRefusedBeforeMint(t, projectlessTask, repo)
		})
	})
	for _, tc := range []struct {
		name      string
		projectID any
	}{
		{"running issue without a claim snapshot", project},
		{"running projectless issue without a claim snapshot", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacyIssue := dbfx.Issue(t, "Legacy token scope", testutil.Cols{"project_id": tc.projectID})
			legacyTask := dbfx.Task(t, agentID, testutil.Cols{
				"issue_id": legacyIssue, "runtime_id": runtimeID, "status": "running",
				"started_at": testutil.Raw("now()"), "originator_user_id": member, "accountable_user_id": member,
			})
			assertRefusedBeforeMint(t, legacyTask, repo)
		})
	}
}

func claimAndStartManagedRepoTestTask(t *testing.T, agentID, runtimeID, taskID string) {
	t.Helper()
	claimed, err := testHandler.Queries.ClaimAgentTask(t.Context(), db.ClaimAgentTaskParams{
		AgentID: parseUUID(agentID), RuntimeID: parseUUID(runtimeID), PrepareLeaseSecs: time.Minute.Seconds(),
	})
	if err != nil {
		t.Fatalf("claim fixture task: %v", err)
	}
	if claimed.ID != parseUUID(taskID) {
		t.Fatalf("claimed task %s, want %s", uuidToString(claimed.ID), taskID)
	}
	if _, err := testHandler.Queries.StartAgentTaskWithSupplement(t.Context(), db.StartAgentTaskWithSupplementParams{TaskID: claimed.ID}); err != nil {
		t.Fatalf("start fixture task: %v", err)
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
