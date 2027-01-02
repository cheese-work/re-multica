package main

import (
	"encoding/json"
	"fmt"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/auth"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func TestCommentVerificationMemberRequestWithoutReviewer(t *testing.T) {
	issueID := createIssue(t, "Request independent verification for a shell block")
	t.Cleanup(func() {
		authRequest(t, http.MethodDelete, "/api/issues/"+issueID, nil).Body.Close()
	})
	commentID := postComment(t, issueID, "```bash host=test-host user=reader\npwd\n```", nil)

	flags := featureflag.NewStaticProvider()
	flags.Set("comment_code_verification", featureflag.Rule{Default: true})
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil,
		RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	timeline := testutil.JSONRequest(http.MethodGet, "/api/issues/"+issueID+"/timeline", nil)
	timeline.Header.Set("Authorization", "Bearer "+testToken)
	timeline.Header.Set("X-Workspace-ID", testWorkspaceID)
	var entries []struct {
		ID       string
		Revision int64
		Blocks   []struct {
			Source string
			Code   string
			State  string
		} `json:"code_block_verifications"`
	}
	testutil.Call(t, router.ServeHTTP, timeline).Want(http.StatusOK).JSON(&entries)
	var revision int64
	for _, entry := range entries {
		if entry.ID == commentID && len(entry.Blocks) == 1 {
			revision = entry.Revision
			block := entry.Blocks[0]
			if block.Source != "```bash host=test-host user=reader\npwd\n```" || block.Code != "pwd\n" || block.State != "unchecked" {
				t.Fatalf("unexpected unchecked block: %+v", block)
			}
		}
	}
	if revision == 0 {
		t.Fatal("missing unchecked block on the timeline before first request")
	}
	stale := testutil.JSONRequest(http.MethodPost, "/api/comments/"+commentID+"/code-block-verifications",
		map[string]int64{"block_index": 0, "revision": revision - 1})
	stale.Header.Set("Authorization", "Bearer "+testToken)
	stale.Header.Set("X-Workspace-ID", testWorkspaceID)
	testutil.Call(t, router.ServeHTTP, stale).Want(http.StatusConflict)

	request := testutil.JSONRequest(http.MethodPost, "/api/comments/"+commentID+"/code-block-verifications",
		map[string]int64{"block_index": 0, "revision": revision})
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("X-Workspace-ID", testWorkspaceID)
	var record struct {
		State string `json:"state"`
	}
	testutil.Call(t, router.ServeHTTP, request).Want(http.StatusAccepted).JSON(&record)
	if record.State != "unchecked" {
		t.Fatalf("verification with no reviewer: got %q, want unchecked", record.State)
	}
}

func TestCommentCodeVerificationReview(t *testing.T) {
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	f.WorkspaceID = f.Workspace(t, "Shell review", "shell-review-"+uuid.NewString())
	f.Member(t, f.WorkspaceID, f.UserID, "owner")
	issueID := f.Issue(t, "Independent shell review")
	flags := featureflag.NewStaticProvider()
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil,
		RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	request := func(token, method, path string, data any, status int) *testutil.Response {
		t.Helper()
		r := testutil.JSONRequest(method, path, data)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Workspace-ID", f.WorkspaceID)
		r.Header.Set("X-Client-Capabilities", "code-verification-v1")
		return testutil.Call(t, router.ServeHTTP, r).Want(status)
	}
	authorRuntime := f.Runtime(t, "Author runtime", testutil.Cols{"provider": "codex"})
	author := f.Agent(t, "Author", authorRuntime)
	authorTask := f.Task(t, author, testutil.Cols{"issue_id": issueID, "runtime_id": authorRuntime, "status": "running",
		"originator_user_id": f.UserID, "accountable_user_id": f.UserID})
	recordLaunch := func(taskID, provider string) {
		t.Helper()
		f.Cleanup(t, "DELETE FROM task_context_receipt WHERE task_id=$1", taskID)
		f.Exec(t, `INSERT INTO task_context_receipt (task_id, workspace_id, receipt)
			VALUES ($1,$2,jsonb_build_object('runtime',$3::text,'resumed_session',false,'schema_version',1))`, taskID, f.WorkspaceID, provider)
	}
	recordLaunch(authorTask, "codex")
	authorToken := insertPilotTestToken(t, f, "mat_", "task_token", "", testutil.Cols{
		"task_id": authorTask, "agent_id": author, "user_id": f.UserID,
	})
	_ = f.Agent(t, "Same-lab agent", f.Runtime(t, "Same-lab runtime", testutil.Cols{
		"provider": "codex", "metadata": testutil.Raw(`'{"capabilities":["code-verification-v1"]}'::jsonb`),
	}))

	const body = "author reasoning must stay private\n\n```bash verify host=fixture user=reader\npwd\n```"
	commentsPath := "/api/issues/" + issueID + "/comments"
	post := func() string {
		t.Helper()
		var comment struct{ ID string }
		request(authorToken, http.MethodPost, commentsPath, map[string]string{"content": body, "type": "comment"}, http.StatusCreated).JSON(&comment)
		f.Cleanup(t, "DELETE FROM comment WHERE id=$1", comment.ID)
		f.Cleanup(t, "DELETE FROM comment_code_verification WHERE comment_id=$1", comment.ID)
		return comment.ID
	}
	hasVerification := func(commentID string) int {
		return f.Count(t, "SELECT count(*) FROM comment_code_verification WHERE comment_id=$1", commentID)
	}
	daemonID := uuid.NewString()
	runtime := f.Runtime(t, "Reviewer runtime", testutil.Cols{"provider": "claude", "daemon_id": daemonID})
	reviewer := f.Agent(t, "Reviewer", runtime)
	daemonToken := insertPilotTestToken(t, f, "mdt_", "daemon_token", "", testutil.Cols{"daemon_id": daemonID, "owner_id": f.UserID})
	offComment := post()
	if hasVerification(offComment) != 0 || f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE agent_id=$1", reviewer) != 0 ||
		strings.Contains(request(testToken, http.MethodGet, commentsPath, nil, http.StatusOK).Text(), "code_block_verifications") {
		t.Fatal("flag off created verification data or changed the comment response")
	}

	f.Exec(t, "UPDATE agent_runtime SET status='offline' WHERE id=$1", runtime)
	flags.Set("comment_code_verification", featureflag.Rule{Default: true})
	commentID := post()
	records := func(id string) []struct{ State string } {
		t.Helper()
		var comments []struct {
			ID      string
			Records []struct{ State string } `json:"code_block_verifications"`
		}
		request(testToken, http.MethodGet, commentsPath, nil, http.StatusOK).JSON(&comments)
		for _, comment := range comments {
			if comment.ID == id {
				return comment.Records
			}
		}
		t.Fatal("comment missing from list")
		return nil
	}
	wantState := func(state string) {
		t.Helper()
		got := records(commentID)
		if len(got) != 1 || got[0].State != state {
			t.Fatalf("got %+v, want one %s record", got, state)
		}
	}
	wantState("unchecked")
	if f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE context->>'workspace_id'=$1 AND context->>'code_verification'='true'", f.WorkspaceID) != 0 {
		t.Fatal("same-lab candidate received a review")
	}

	f.Exec(t, "UPDATE agent_runtime SET status='online' WHERE id=$1", runtime)
	verify := "/api/comments/" + commentID + "/code-block-verifications"
	requestReview := func() {
		request(testToken, http.MethodPost, verify, map[string]int{"block_index": 0}, http.StatusAccepted)
	}
	requestReview()
	if got := records(commentID); len(got) != 1 || got[0].State != "unchecked" {
		t.Errorf("runtime without advertised capability got %+v, want unchecked", got)
	}
	f.Exec(t, `UPDATE agent_runtime SET metadata='{"capabilities":["code-verification-v1"]}' WHERE id=$1`, runtime)
	requestReview()
	requestReview()
	wantState("checking")
	if queued := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE agent_id=$1", reviewer); queued != 1 {
		t.Fatalf("duplicate request queued %d reviews", queued)
	}
	assignedTask := func() string {
		t.Helper()
		var id string
		f.QueryRow(t, "SELECT task_id::text FROM comment_code_verification WHERE comment_id=$1", commentID).Scan(&id)
		f.Cleanup(t, "DELETE FROM agent_task_queue WHERE id=$1", id)
		f.Cleanup(t, "DELETE FROM task_token WHERE task_id=$1", id)
		f.Cleanup(t, "DELETE FROM inbox_item WHERE workspace_id=$1 AND details->>'task_id'=$2", f.WorkspaceID, id)
		return id
	}
	assertNoQuickCreateInbox := func(id string) {
		t.Helper()
		if f.Count(t, `SELECT count(*) FROM inbox_item
			WHERE workspace_id=$1 AND details->>'task_id'=$2 AND type LIKE 'quick_create_%'`, f.WorkspaceID, id) != 0 {
			t.Errorf("verification task %s created a quick-create inbox row", id)
		}
	}
	reviewTask := assignedTask()
	var claim struct {
		Task struct {
			ID               string
			CodeVerification bool   `json:"code_verification"`
			Prompt           string `json:"quick_create_prompt"`
			Prior            string `json:"prior_session_id"`
			Dispatched       string `json:"dispatched_at"`
		}
	}
	claimPath := "/api/daemon/runtimes/" + runtime + "/tasks/claim"
	request(daemonToken, http.MethodPost, claimPath, nil, http.StatusOK).JSON(&claim)
	if claim.Task.ID != reviewTask || !claim.Task.CodeVerification || claim.Task.Prior != "" ||
		!strings.Contains(claim.Task.Prompt, "Never execute") || !strings.Contains(claim.Task.Prompt, "pwd") || !strings.Contains(claim.Task.Prompt, `"purpose":`) ||
		strings.Contains(claim.Task.Prompt, "author reasoning") {
		t.Fatalf("review claim is missing or unsafe: %+v", claim.Task)
	}

	verdict := map[string]string{"output": `{"state":"read_only","reads":"current directory","writes":"none","network":"none","note":"fixture verdict"}`}
	taskPath := "/api/daemon/tasks/" + reviewTask
	forged := testutil.JSONRequest(http.MethodPost, taskPath+"/complete", verdict)
	forged.Header.Set("Authorization", "Bearer "+authorToken)
	response := testutil.Call(t, router.ServeHTTP, forged)
	if response.Code != http.StatusUnauthorized && response.Code != http.StatusForbidden {
		t.Fatalf("author forged reviewer completion: %d %s", response.Code, response.Text())
	}
	otherDaemon := insertPilotTestToken(t, f, "mdt_", "daemon_token", "", testutil.Cols{"daemon_id": uuid.NewString(), "owner_id": f.UserID})
	request(otherDaemon, http.MethodPost, taskPath+"/complete", verdict, http.StatusNotFound)
	otherAgent := f.Agent(t, "Unassigned agent on reviewer daemon", runtime)
	otherTask := f.Task(t, otherAgent, testutil.Cols{"runtime_id": runtime, "issue_id": issueID, "status": "running"})
	request(daemonToken, http.MethodPost, "/api/daemon/tasks/"+otherTask+"/complete", verdict, http.StatusOK)
	wantState("checking")

	request(daemonToken, http.MethodPost, taskPath+"/start",
		map[string]string{"runtime_id": runtime, "dispatched_at": claim.Task.Dispatched}, http.StatusOK)
	recordLaunch(reviewTask, "claude")
	request(daemonToken, http.MethodPost, taskPath+"/complete", verdict, http.StatusOK)
	assertNoQuickCreateInbox(reviewTask)
	requestReview()
	wantState("read_only")
	if timeline := request(testToken, http.MethodGet, "/api/issues/"+issueID+"/timeline", nil, http.StatusOK).Text(); !strings.Contains(timeline, "code_block_verifications") {
		t.Error("timeline did not expose verification")
	}

	// A mistyped proof field must not let a partially decoded verdict through.
	f.Exec(t, `UPDATE comment_code_verification SET verdict=jsonb_set(verdict, '{reads}', '42'::jsonb) WHERE comment_id=$1`, commentID)
	wantState("unchecked")
	f.Exec(t, `UPDATE comment_code_verification SET verdict=jsonb_set(verdict, '{reads}', '"current directory"'::jsonb) WHERE comment_id=$1`, commentID)

	request(authorToken, http.MethodPut, "/api/comments/"+commentID,
		map[string]string{"content": strings.NewReplacer(" verify ", " ", "pwd", "whoami").Replace(body)}, http.StatusOK)
	for _, record := range records(commentID) {
		if record.State == "read_only" {
			t.Fatal("edited block inherited the original verdict")
		}
	}
	for _, outcome := range []string{"cancelled", "failed", "invalid verdict"} {
		commentID = post()
		verify = "/api/comments/" + commentID + "/code-block-verifications"
		failedTask := assignedTask()
		failedPath := "/api/daemon/tasks/" + failedTask
		if outcome == "cancelled" {
			request(testToken, http.MethodPost, "/api/tasks/"+failedTask+"/cancel", nil, http.StatusOK)
		} else {
			request(daemonToken, http.MethodPost, claimPath, nil, http.StatusOK).JSON(&claim)
			if claim.Task.ID != failedTask {
				t.Fatalf("claimed %s, want %s", claim.Task.ID, failedTask)
			}
			request(daemonToken, http.MethodPost, failedPath+"/start",
				map[string]string{"runtime_id": runtime, "dispatched_at": claim.Task.Dispatched}, http.StatusOK)
			recordLaunch(failedTask, "claude")
			if outcome == "failed" {
				request(daemonToken, http.MethodPost, failedPath+"/fail",
					map[string]string{"error": "fixture failure", "failure_reason": "runtime_offline"}, http.StatusOK)
			} else {
				request(daemonToken, http.MethodPost, failedPath+"/complete",
					map[string]string{"output": "invalid JSON"}, http.StatusOK)
			}
		}
		assertNoQuickCreateInbox(failedTask)
		wantState("unchecked")
		if f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE retry_of_task_id=$1", failedTask) != 0 {
			t.Errorf("%s: review spawned an automatic retry", outcome)
		}
		requestReview()
		retryTask := assignedTask()
		if retryTask == failedTask {
			t.Errorf("%s: re-request reused terminal task %s", outcome, retryTask)
			continue
		}
		wantState("checking")
		request(daemonToken, http.MethodPost, claimPath, nil, http.StatusOK).JSON(&claim)
		if claim.Task.ID != retryTask {
			t.Fatalf("claimed %s, want retry %s", claim.Task.ID, retryTask)
		}
		retryPath := "/api/daemon/tasks/" + retryTask
		request(daemonToken, http.MethodPost, retryPath+"/start",
			map[string]string{"runtime_id": runtime, "dispatched_at": claim.Task.Dispatched}, http.StatusOK)
		recordLaunch(retryTask, "claude")
		request(daemonToken, http.MethodPost, retryPath+"/complete",
			map[string]string{"output": "```json\n" + verdict["output"] + "\n```"}, http.StatusOK)
		assertNoQuickCreateInbox(retryTask)
		wantState("read_only")
		if outcome == "invalid verdict" {
			request(testToken, http.MethodDelete, "/api/issues/"+issueID, nil, http.StatusNoContent)
		} else {
			request(authorToken, http.MethodDelete, "/api/comments/"+commentID, nil, http.StatusNoContent)
		}
		if hasVerification(commentID) != 0 {
			t.Errorf("%s: deletion left a verification record", outcome)
		}
	}

}

func TestCommentCodeVerificationOpenerEdits(t *testing.T) {
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	issueID := f.Issue(t, "Review opener edits")
	flags := featureflag.NewStaticProvider()
	flags.Set("comment_code_verification", featureflag.Rule{Default: true})
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil,
		RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	for _, tt := range []struct{ name, before, after string }{
		{"indent", "```bash\n  printf sample\n```", "  ```bash\n  printf sample\n```"},
		{"quote", "> ```bash\n> printf sample\n> ```", "```bash\n> printf sample\n> ```"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			commentID := f.Comment(t, issueID, tt.before)
			read := func(want string) string {
				t.Helper()
				r := testutil.JSONRequest(http.MethodGet, "/api/issues/"+issueID+"/timeline", nil)
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set("X-Workspace-ID", f.WorkspaceID)
				var entries []struct {
					ID     string
					Blocks []struct {
						SHA256 string
						State  string
					} `json:"code_block_verifications"`
				}
				testutil.Call(t, router.ServeHTTP, r).Want(http.StatusOK).JSON(&entries)
				for _, entry := range entries {
					if entry.ID == commentID && len(entry.Blocks) == 1 && entry.Blocks[0].State == want {
						return entry.Blocks[0].SHA256
					}
				}
				t.Fatalf("expected one %s block for comment %s", want, commentID)
				return ""
			}
			key := read("unchecked")
			f.Cleanup(t, "DELETE FROM comment_code_verification WHERE comment_id=$1", commentID)
			f.Exec(t, `INSERT INTO comment_code_verification (comment_id, sha256, language, host, run_user, author_lab, verdict)
				VALUES ($1,$2,'bash','','','openai',jsonb_build_object('state','read_only','reviewer_agent_id',$3::text,'reviewer_lab','anthropic'))`,
				commentID, key, uuid.NewString())
			read("read_only")
			r := testutil.JSONRequest(http.MethodPut, "/api/comments/"+commentID, map[string]string{"content": tt.after})
			r.Header.Set("Authorization", "Bearer "+testToken)
			r.Header.Set("X-Workspace-ID", f.WorkspaceID)
			testutil.Call(t, router.ServeHTTP, r).Want(http.StatusOK)
			if read("unchecked") == key {
				t.Fatal("opener edit retained the original proof key")
			}
		})
	}
}

func TestCommentCodeVerificationRunScope(t *testing.T) {
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	f.WorkspaceID = f.Workspace(t, "Review run scope", "review-run-scope-"+uuid.NewString())
	f.Member(t, f.WorkspaceID, f.UserID, "owner")
	other := f.User(t, "Second reviewer", uuid.NewString()+"@example.test")
	f.Member(t, f.WorkspaceID, other, "member")
	oldProject := f.Project(t, "First project", testutil.Cols{"visibility": "private"})
	newProject := f.Project(t, "Second project", testutil.Cols{"visibility": "private"})
	for _, pair := range [][2]string{{oldProject, f.UserID}, {newProject, other}} {
		f.InsertNoID(t, "project_member", testutil.Cols{
			"workspace_id": f.WorkspaceID, "project_id": pair[0], "user_id": pair[1],
		}, "project_id = $1 AND user_id = $2", pair[0], pair[1])
	}
	issue := f.Issue(t, "Shell review", testutil.Cols{"project_id": oldProject})
	comment := f.Comment(t, issue, "Sample")
	runtime := f.Runtime(t, "Review runtime")
	agent := f.Agent(t, "Review agent", runtime, testutil.Cols{"visibility": "workspace", "permission_mode": "public_to"})
	f.Insert(t, "agent_invocation_target", testutil.Cols{"agent_id": agent, "target_type": "workspace", "target_id": f.WorkspaceID})
	run := f.Task(t, agent, testutil.Cols{"runtime_id": runtime, "status": "queued",
		"context":            fmt.Sprintf(`{"type":"quick_create","workspace_id":%q,"code_verification":true}`, f.WorkspaceID),
		"originator_user_id": f.UserID, "accountable_user_id": f.UserID,
	})
	f.Cleanup(t, "DELETE FROM comment_code_verification WHERE task_id=$1", run)
	f.Exec(t, `INSERT INTO comment_code_verification (comment_id, sha256, language, host, run_user, author_lab, task_id)
		VALUES ($1,'sample','bash','','','',$2)`, comment, run)

	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	otherToken := mintScopedPATDirect(t, other, []string{auth.PATScopeFull}, f.WorkspaceID)
	call := func(token, method, path string, status int) *testutil.Response {
		t.Helper()
		r := testutil.JSONRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Workspace-ID", f.WorkspaceID)
		return testutil.Call(t, router.ServeHTTP, r).Want(status)
	}
	taskPath := "/api/tasks/" + run
	check := func(token string, allowed bool) {
		t.Helper()
		want := http.StatusNotFound
		if allowed {
			want = http.StatusOK
		}
		call(token, http.MethodGet, taskPath+"/messages", want)
		call(token, http.MethodGet, taskPath+"/usage", want)
		for _, path := range []string{"/api/agents/" + agent + "/tasks", "/api/agent-task-snapshot"} {
			var runs []struct{ ID string }
			call(token, http.MethodGet, path, http.StatusOK).JSON(&runs)
			found := slices.ContainsFunc(runs, func(row struct{ ID string }) bool { return row.ID == run })
			if found != allowed {
				t.Errorf("%s: run present = %t, want %t", path, found, allowed)
			}
		}
	}
	audience := newPrivateProjectAudience(db.New(testPool))
	checkEvent := func(user string) {
		t.Helper()
		for _, kind := range []string{protocol.EventTaskMessage, protocol.EventTaskQueued} {
			readers, scoped, err := audience.Audience(t.Context(), &outboundEvent{Event: events.Event{
				Type: kind, WorkspaceID: f.WorkspaceID, TaskID: run,
			}})
			if err != nil || !scoped || !slices.Equal(readers, []string{user}) {
				t.Errorf("%s: readers %v, scoped %t, error %v; want %s", kind, readers, scoped, err, user)
			}
		}
	}

	check(otherToken, false)
	check(testToken, true)
	checkEvent(f.UserID)
	call(otherToken, http.MethodPost, taskPath+"/cancel", http.StatusNotFound)
	call(testToken, http.MethodPost, taskPath+"/cancel", http.StatusOK)
	f.Exec(t, "UPDATE agent_task_queue SET status='queued', completed_at=NULL WHERE id=$1", run)

	f.Exec(t, "UPDATE issue SET project_id=$2 WHERE id=$1", issue, newProject)
	check(testToken, false)
	check(otherToken, true)
	checkEvent(other)

	f.InsertNoID(t, "project_member", testutil.Cols{
		"workspace_id": f.WorkspaceID, "project_id": oldProject, "user_id": other,
	}, "project_id = $1 AND user_id = $2", oldProject, other)
	f.Exec(t, "UPDATE comment SET deleted_at=now() WHERE id=$1", comment)
	check(otherToken, false)
	readers, scoped, err := audience.Audience(t.Context(), &outboundEvent{Event: events.Event{
		Type: protocol.EventTaskMessage, WorkspaceID: f.WorkspaceID, TaskID: run,
	}})
	if err != nil || !scoped || len(readers) != 0 {
		t.Errorf("deleted source: readers %v, scoped %t, error %v", readers, scoped, err)
	}
}

func TestCommentCodeVerificationAdmission(t *testing.T) {
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	flags := featureflag.NewStaticProvider()
	flags.Set("comment_code_verification", featureflag.Rule{Default: true})
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil,
		RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	makeWorkspace := func() (string, string) {
		t.Helper()
		f.WorkspaceID = f.Workspace(t, "Admission test", "admission-"+uuid.NewString())
		f.Member(t, f.WorkspaceID, f.UserID, "owner")
		runtime := f.Runtime(t, "Reviewer runtime", testutil.Cols{"provider": "claude",
			"metadata": testutil.Raw(`'{"capabilities":["code-verification-v1"]}'::jsonb`)})
		agent := f.Agent(t, "Reviewer", runtime)
		f.Cleanup(t, "DELETE FROM agent_task_queue WHERE agent_id=$1", agent)
		return f.WorkspaceID, f.Issue(t, "Sample issue")
	}
	makeComment := func(issue string) string {
		t.Helper()
		id := f.Comment(t, issue, "```bash\npwd\n```")
		f.Cleanup(t, "DELETE FROM comment_code_verification WHERE comment_id=$1", id)
		return id
	}
	request := func(workspace, id string) *httptest.ResponseRecorder {
		r := testutil.JSONRequest(http.MethodPost, "/api/comments/"+id+"/code-block-verifications", map[string]int{"block_index": 0})
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Workspace-ID", workspace)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	wantState := func(w *httptest.ResponseRecorder, want string) {
		t.Helper()
		var response struct{ State string }
		if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.State != want {
			t.Errorf("verification response = %d %s; want %s", w.Code, w.Body.String(), want)
		}
	}
	workspace, issue := makeWorkspace()
	const limit = 10
	const requests = limit + 4
	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, requests)
	for range requests {
		id := makeComment(issue)
		wg.Go(func() { results <- request(workspace, id) })
	}
	wg.Wait()
	close(results)
	for response := range results {
		var body struct{ State string }
		if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &body) != nil ||
			(body.State != "waiting" && body.State != "checking") {
			t.Errorf("verification response = %d %s", response.Code, response.Body.String())
		}
	}
	countRuns := func(ws string) int {
		t.Helper()
		return f.Count(t, `SELECT count(*) FROM agent_task_queue
			WHERE context->>'workspace_id'=$1 AND context->>'code_verification'='true'`, ws)
	}
	if queued := countRuns(workspace); queued != limit {
		t.Fatalf("%d runs queued concurrently, want %d", queued, limit)
	}
	oldest := func(offset int) string {
		t.Helper()
		var id string
		f.QueryRow(t, `SELECT v.comment_id::text FROM comment_code_verification v JOIN comment c ON c.id=v.comment_id
			WHERE c.workspace_id=$1 AND v.requested_at IS NOT NULL ORDER BY v.requested_at, v.comment_id OFFSET $2 LIMIT 1`,
			workspace, offset).Scan(&id)
		return id
	}
	first := oldest(0)
	wantState(request(workspace, first), "waiting")
	if oldest(0) != first {
		t.Fatal("a repeat request lost its place in line")
	}
	edited, deleted := oldest(1), oldest(2)
	f.Exec(t, "UPDATE comment SET revision=revision+1 WHERE id=$1", edited)
	f.Exec(t, "UPDATE comment SET deleted_at=now() WHERE id=$1", deleted)

	authorRuntime := f.Runtime(t, "Author runtime", testutil.Cols{"provider": "codex"})
	author := f.Agent(t, "Verification author", authorRuntime)
	authorTask := f.Task(t, author, testutil.Cols{
		"runtime_id": authorRuntime, "issue_id": issue, "status": "running",
		"originator_user_id": f.UserID, "accountable_user_id": f.UserID,
	})
	f.Cleanup(t, "DELETE FROM task_context_receipt WHERE task_id=$1", authorTask)
	f.Exec(t, `INSERT INTO task_context_receipt (task_id, workspace_id, receipt)
		VALUES ($1,$2,'{"runtime":"codex","schema_version":1}')`, authorTask, workspace)
	authorToken := insertPilotTestToken(t, f, "mat_", "task_token", "", testutil.Cols{
		"task_id": authorTask, "agent_id": author, "user_id": f.UserID,
	})
	post := testutil.JSONRequest(http.MethodPost, "/api/issues/"+issue+"/comments",
		map[string]string{"type": "comment", "content": "```bash verify\npwd\n```"})
	post.Header.Set("Authorization", "Bearer "+authorToken)
	post.Header.Set("X-Workspace-ID", workspace)
	var marked struct{ ID string }
	testutil.Call(t, router.ServeHTTP, post).Want(http.StatusCreated).JSON(&marked)
	f.Cleanup(t, "DELETE FROM comment_code_verification WHERE comment_id=$1", marked.ID)
	f.Cleanup(t, "DELETE FROM comment WHERE id=$1", marked.ID)
	if countRuns(workspace) != limit || f.Count(t, `SELECT count(*) FROM comment_code_verification
		WHERE comment_id=$1 AND requested_at IS NOT NULL AND task_id IS NULL`, marked.ID) != 1 {
		t.Fatal("an automatic request did not share the manual request limit")
	}
	remove := testutil.JSONRequest(http.MethodDelete, "/api/comments/"+marked.ID, nil)
	remove.Header.Set("Authorization", "Bearer "+authorToken)
	remove.Header.Set("X-Workspace-ID", workspace)
	testutil.Call(t, router.ServeHTTP, remove).Want(http.StatusNoContent)

	otherWorkspace, otherIssue := makeWorkspace()
	wantState(request(otherWorkspace, makeComment(otherIssue)), "checking")
	if countRuns(otherWorkspace) != 1 {
		t.Fatal("the other workspace could not use its own capacity")
	}

	// An old queued run may still start now and must keep its reservation.
	f.Exec(t, `UPDATE agent_task_queue SET created_at=$2
		WHERE context->>'workspace_id'=$1 AND context->>'code_verification'='true'`, workspace, time.Now().Add(-2*time.Hour))
	_, restarted := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil,
		RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	sweep := func() {
		t.Helper()
		if _, err := restarted.AdmitWaitingCodeVerifications(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	if countRuns(workspace) != limit {
		t.Fatal("a pending run lost its reservation")
	}
	// Free only one slot. A recent start counts even when it was queued long ago.
	f.Exec(t, `UPDATE agent_task_queue SET status='completed',
		started_at=CASE WHEN id=(SELECT min_task.id FROM agent_task_queue min_task
			WHERE min_task.context->>'workspace_id'=$1 ORDER BY min_task.id LIMIT 1)
			THEN created_at ELSE now() END
		WHERE context->>'workspace_id'=$1 AND context->>'code_verification'='true'`, workspace)
	sweep()
	if countRuns(workspace) != limit+1 ||
		f.Count(t, "SELECT count(*) FROM comment_code_verification WHERE comment_id=$1 AND task_id IS NOT NULL", first) != 1 {
		t.Fatal("the oldest request did not start when one slot opened")
	}
	f.Exec(t, `UPDATE agent_task_queue SET started_at=created_at
		WHERE context->>'workspace_id'=$1 AND status='completed'`, workspace)
	sweep()
	if countRuns(workspace) != limit+2 ||
		f.Count(t, "SELECT count(*) FROM comment_code_verification WHERE comment_id IN ($1,$2) AND task_id IS NOT NULL", edited, deleted) != 0 {
		t.Fatal("the sweep failed to preserve the live request and discard stale requests")
	}
}
