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
	request := testutil.JSONRequest(http.MethodPost, "/api/comments/"+commentID+"/code-block-verifications",
		map[string]int{"block_index": 0})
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
	_ = f.Agent(t, "Same-lab agent", f.Runtime(t, "Same-lab runtime", testutil.Cols{"provider": "codex"}))

	const body = "author reasoning must stay private\n\n```bash verify host=fixture user=reader\npwd\n```"
	commentsPath := "/api/issues/" + issueID + "/comments"
	post := func() string {
		t.Helper()
		var comment struct{ ID string }
		request(authorToken, http.MethodPost, commentsPath, map[string]string{"content": body, "type": "comment"}, http.StatusCreated).JSON(&comment)
		f.Cleanup(t, "DELETE FROM comment WHERE id=$1", comment.ID)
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
	for range 2 {
		request(testToken, http.MethodPost, verify, map[string]int{"block_index": 0}, http.StatusAccepted)
	}
	wantState("checking")
	if queued := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE agent_id=$1", reviewer); queued != 1 {
		t.Fatalf("duplicate request queued %d reviews", queued)
	}
	var reviewTask string
	f.QueryRow(t, "SELECT task_id::text FROM comment_code_verification WHERE comment_id=$1", commentID).Scan(&reviewTask)
	f.Cleanup(t, "DELETE FROM agent_task_queue WHERE id=$1", reviewTask)
	f.Cleanup(t, "DELETE FROM task_token WHERE task_id=$1", reviewTask)
	var claim struct {
		Task struct {
			ID               string
			CodeVerification bool   `json:"code_verification"`
			Prompt           string `json:"quick_create_prompt"`
			Prior            string `json:"prior_session_id"`
			Dispatched       string `json:"dispatched_at"`
		}
	}
	request(daemonToken, http.MethodPost, "/api/daemon/runtimes/"+runtime+"/tasks/claim", nil, http.StatusOK).JSON(&claim)
	if claim.Task.ID != reviewTask || !claim.Task.CodeVerification || claim.Task.Prior != "" ||
		!strings.Contains(claim.Task.Prompt, "Never execute") || !strings.Contains(claim.Task.Prompt, "pwd") ||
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
	wantState("read_only")

	request(authorToken, http.MethodPut, "/api/comments/"+commentID,
		map[string]string{"content": strings.Replace(body, "pwd", "whoami", 1)}, http.StatusOK)
	for _, record := range records(commentID) {
		if record.State == "read_only" {
			t.Fatal("edited block inherited the original verdict")
		}
	}
}
