package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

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
