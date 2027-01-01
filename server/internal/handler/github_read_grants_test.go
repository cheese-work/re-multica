package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestGitHubReadGrantMint(t *testing.T) {
	const repoA = "https://github.com/example/alpha"
	const repoB = "https://github.com/example/beta"
	const daemonID = "read-grant-fixture"

	configureManagedRepoGrantEncryption(t)
	fake := newFakeRepositoryGitHub(t, "example")
	linkGitHubInstallation(t, testWorkspaceID, "example")
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": repoA}, {"url": repoB}})
	projectA := dbfx.Project(t, "Read scope A")
	projectB := dbfx.Project(t, "Read scope B")
	for _, project := range []string{projectA, projectB} {
		for _, repo := range []string{repoA, repoB} {
			dbfx.Exec(t, `INSERT INTO project_resource (project_id,workspace_id,resource_type,resource_ref,position)
				VALUES ($1,$2,'github_repo',jsonb_build_object('url',$3::text),0)`, project, testWorkspaceID, repo)
		}
		dbfx.Cleanup(t, "DELETE FROM project_resource WHERE project_id=$1", project)
	}
	runtime := dbfx.Runtime(t, "Read grant runtime", testutil.Cols{"daemon_id": daemonID})
	agent := dbfx.Agent(t, "Read grant agent", runtime)
	issueA := dbfx.Issue(t, "Read grant issue A", testutil.Cols{"project_id": projectA})
	issueB := dbfx.Issue(t, "Read grant issue B", testutil.Cols{"project_id": projectB})
	run := func(t *testing.T, issue string) string {
		id := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": runtime})
		claimAndStartManagedRepoTestTask(t, agent, runtime, id)
		return id
	}
	taskA, taskB := run(t, issueA), run(t, issueB)
	taskWithoutProject := run(t, dbfx.Issue(t, "Projectless read grant task"))
	legacyIssue := dbfx.Issue(t, "Legacy read grant issue", testutil.Cols{"project_id": projectA})
	legacyTask := dbfx.Task(t, agent, testutil.Cols{"issue_id": legacyIssue, "runtime_id": runtime, "status": "running", "started_at": testutil.Raw("now()")})
	chat := dbfx.ChatSession(t, agent, testutil.Cols{"creator_id": testUserID, "project_id": projectA})
	chatTask := dbfx.Task(t, agent, testutil.Cols{"chat_session_id": chat, "runtime_id": runtime, "status": "running", "started_at": testutil.Raw("now()")})
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || jsonb_build_object(
		'agent_git_identity_mode', 'bot', 'github_read_grants', jsonb_build_object(
			'enabled', true, 'revision', 1, 'grants', jsonb_build_array(
				jsonb_build_object('project_id',$2::text,'agent_id',$4::text,'repository','example/alpha'),
				jsonb_build_object('project_id',$3::text,'agent_id',$4::text,'repository','example/beta')
			))) WHERE id=$1`, testWorkspaceID, projectA, projectB, agent)
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE workspace SET settings = settings - 'github_read_grants' - 'agent_git_identity_mode' WHERE id=$1`, testWorkspaceID)
	})
	request := func(task string, fields map[string]any, runtimeDaemonID string) *httptest.ResponseRecorder {
		fields["task_id"] = task
		r := newDaemonTokenRequest(http.MethodPost, "/github/repo-token", fields, testWorkspaceID, runtimeDaemonID)
		r = r.WithContext(middleware.WithDaemonTokenOwnerID(r.Context(), testUserID))
		w := httptest.NewRecorder()
		testHandler.IssueDaemonGitHubRepoToken(w, withURLParam(r, "workspaceId", testWorkspaceID))
		return w
	}
	scoped := func(repo string) map[string]any { return map[string]any{"repo_url": repo, "read_grant": true} }
	refuse := func(t *testing.T, task string, fields map[string]any, runtimeDaemonID string) {
		t.Helper()
		fake.mu.Lock()
		before := len(fake.requests)
		fake.mu.Unlock()
		w := request(task, fields, runtimeDaemonID)
		fake.mu.Lock()
		calls := len(fake.requests) - before
		fake.mu.Unlock()
		var reply map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &reply)
		if _, hasToken := reply["token"]; w.Code != http.StatusForbidden || calls != 0 || hasToken {
			t.Fatalf("HTTP %d, mint calls %d, token field %v; want 403 and no mint or token", w.Code, calls, hasToken)
		}
	}
	for _, tc := range []struct {
		name, task, runtimeDaemonID string
		fields                      map[string]any
	}{
		{"same agent different project grant", taskA, daemonID, scoped(repoB)},
		{"legacy protocol", taskA, daemonID, map[string]any{"repo_url": repoA}},
		{"multiple repos", taskA, daemonID, map[string]any{"repo_urls": []string{repoA, repoB}, "read_grant": true}},
		{"ambiguous repos", taskA, daemonID, map[string]any{"repo_url": repoA, "repo_urls": []string{repoB}, "read_grant": true}},
		{"wrong runtime", taskA, "another-daemon", scoped(repoA)},
		{"chat", chatTask, daemonID, scoped(repoA)},
		{"missing project", taskWithoutProject, daemonID, scoped(repoA)},
		{"missing frozen project", legacyTask, daemonID, scoped(repoA)},
		{"missing task", "", daemonID, scoped(repoA)},
		{"package run", taskA, daemonID, map[string]any{"purpose": "package-run", "repo_url": repoA}},
		{"redirect form", taskA, daemonID, scoped(repoA + "?redirect=example")},
	} {
		t.Run(tc.name, func(t *testing.T) { refuse(t, tc.task, tc.fields, tc.runtimeDaemonID) })
	}
	mint := func(t *testing.T, task, repo, name string) {
		t.Helper()
		w := request(task, scoped(repo), daemonID)
		var reply daemonGitHubRepoTokenResponse
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != http.StatusOK ||
			reply.Token != fakeRepositoryToken || !reply.Managed || reply.Repo != name {
			t.Fatalf("read grant control: HTTP %d, managed %v, repository %q", w.Code, reply.Managed, reply.Repo)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		var last map[string]any
		for _, request := range fake.requests {
			if request["repositories"] != nil {
				last = request
			}
		}
		if !reflect.DeepEqual(last["repositories"], []any{name}) ||
			!reflect.DeepEqual(last["permissions"], map[string]any{"contents": "read", "metadata": "read"}) {
			t.Errorf("GitHub mint request repositories=%v permissions=%v", last["repositories"], last["permissions"])
		}
	}
	t.Run("A then B", func(t *testing.T) {
		mint(t, taskA, repoA, "alpha")
		mint(t, taskB, repoB, "beta")
	})
	t.Run("move then mint", func(t *testing.T) {
		move := newRequest(http.MethodPut, "/api/issues/"+issueA, map[string]any{"project_id": projectB})
		move.Header.Set("X-Actor-Source", "task_token")
		move.Header.Set("X-Agent-ID", agent)
		moved := httptest.NewRecorder()
		testHandler.UpdateIssue(moved, withURLParam(move, "id", issueA))
		if moved.Code != http.StatusOK {
			t.Fatalf("move fixture: HTTP %d: %s", moved.Code, moved.Body.String())
		}
		refuse(t, taskA, scoped(repoB), daemonID)
		refuse(t, taskA, scoped(repoA), daemonID)
		// Reclaim refreshes the delivery lease and preserves the earlier snapshot.
		reclaimIssue := dbfx.Issue(t, "Reclaimed read grant issue", testutil.Cols{"project_id": projectA})
		reclaimTask := dbfx.Task(t, agent, testutil.Cols{"issue_id": reclaimIssue, "runtime_id": runtime})
		claimed, err := testHandler.Queries.ClaimAgentTask(t.Context(), db.ClaimAgentTaskParams{
			AgentID: parseUUID(agent), RuntimeID: parseUUID(runtime), PrepareLeaseSecs: time.Minute.Seconds(),
		})
		if err != nil || claimed.ID != parseUUID(reclaimTask) || claimed.ClaimedProjectID != parseUUID(projectA) {
			t.Fatalf("initial claim fixture failed: %v", err)
		}
		dbfx.Exec(t, "UPDATE issue SET project_id=$2 WHERE id=$1", reclaimIssue, projectB)
		reclaimed, err := testHandler.Queries.ReclaimDispatchedTasks(t.Context(), db.ReclaimDispatchedTasksParams{
			RuntimeIds: []pgtype.UUID{parseUUID(runtime)}, ExcludeTaskIds: []pgtype.UUID{}, RecoverNow: true,
			DeliveryWindowSecs: time.Hour.Seconds(), PrepareLeaseSecs: time.Minute.Seconds(), MaxTasks: 1,
		})
		if err != nil || len(reclaimed) != 1 || reclaimed[0].ID != claimed.ID || reclaimed[0].ClaimedProjectID != claimed.ClaimedProjectID {
			t.Fatalf("reclaim failed to keep the original project: %v", err)
		}
		if _, err := testHandler.Queries.StartAgentTaskWithSupplement(t.Context(), db.StartAgentTaskWithSupplementParams{TaskID: claimed.ID}); err != nil {
			t.Fatal(err)
		}
		refuse(t, reclaimTask, scoped(repoB), daemonID)
		dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1", taskA)
		mint(t, run(t, issueA), repoB, "beta")
	})
	t.Run("excess provider permissions are revoked", func(t *testing.T) {
		fake.permissions = map[string]string{"contents": "write", "metadata": "read"}
		defer func() { fake.permissions = nil }()
		w := request(taskB, scoped(repoB), daemonID)
		var response daemonGitHubRepoTokenResponse
		_ = json.Unmarshal(w.Body.Bytes(), &response)
		if w.Code != http.StatusBadGateway || response.Token != "" || fake.revoked == 0 {
			t.Errorf("overbroad GitHub response: HTTP %d, want 502, revocation and no token", w.Code)
		}
	})

}

func TestGitHubReadGrantClaimCapability(t *testing.T) {
	for _, tc := range []struct {
		name     string
		header   string
		policy   bool
		wantTask bool
	}{
		{"old daemon policy on", "", true, false},
		{"new daemon policy on", protocol.DaemonCapabilityGitHubReadGrantV1, true, true},
		{"old daemon policy off", "", false, true},
	} {
		for _, batch := range []bool{false, true} {
			name := tc.name + "/single"
			if batch {
				name = tc.name + "/batch"
			}
			t.Run(name, func(t *testing.T) {
				dbfx.Exec(t, `UPDATE workspace SET settings = settings || jsonb_build_object(
					'github_read_grants', jsonb_build_object('revision', 1, 'enabled', $2::boolean))
					WHERE id=$1`, testWorkspaceID, tc.policy)
				t.Cleanup(func() {
					dbfx.Exec(t, `UPDATE workspace SET settings = settings - 'github_read_grants' WHERE id=$1`, testWorkspaceID)
				})
				ctx := t.Context()
				runtimeID := createClaimReclaimRuntime(t, ctx, name)
				agent, issue := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, name)
				taskID := seedQueuedIssueTask(t, ctx, agent, runtimeID, issue)

				var got *AgentTaskResponse
				if batch {
					body := testutil.Decode[struct{ Tasks []AgentTaskResponse }](t, testHandler.ClaimTasksByRuntime,
						batchClaimRequest(testWorkspaceID, []string{runtimeID}, 1, tc.header), http.StatusOK)
					if len(body.Tasks) > 1 {
						t.Fatalf("claimed %d tasks, want at most one", len(body.Tasks))
					}
					if len(body.Tasks) == 1 {
						got = &body.Tasks[0]
					}
				} else {
					req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil)
					req.Header.Set("X-Client-Capabilities", tc.header)
					body := testutil.Decode[struct{ Task *AgentTaskResponse }](t, testHandler.ClaimTaskByRuntime,
						withURLParam(req, "runtimeId", runtimeID), http.StatusOK)
					got = body.Task
				}
				if !tc.wantTask {
					if got != nil {
						t.Fatal("old daemon received a task while GitHub read grants were enabled")
					}
					var status, reason string
					dbfx.QueryRow(t, `SELECT status, failure_reason FROM agent_task_queue WHERE id=$1`, taskID).Scan(&status, &reason)
					if status != "failed" || reason != "runtime_access_denied" {
						t.Fatalf("denied claim settled as %s/%s", status, reason)
					}
				} else if got == nil || got.ID != taskID || got.GitHubReadGrant != tc.policy {
					t.Fatal("supported claim did not deliver the expected task and policy")
				}
			})
		}
	}
}
