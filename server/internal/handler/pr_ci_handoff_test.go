package handler

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestPRCIHandoffAfterStaleWakeup(t *testing.T) {
	ctx := t.Context()
	review := createTestCustomStatus(t, "agent_review", "started").Key
	project := createWorkflowTestProject(t, "CI handoff "+workflowTestSuffix())
	wf := createTestWorkflow(t, "CI handoff "+workflowTestSuffix(), "in_review", "in_progress", review)
	setProjectWorkflow(t, project, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	runtime := dbfx.Runtime(t, "build")
	worker := dbfx.Agent(t, "worker", runtime)
	reviewer := dbfx.Agent(t, "reviewer", dbfx.Runtime(t, "review"))
	setWorkflowHandoff(t, wf.ID, review, handToAgent(reviewer, "Review the PR")).Want(http.StatusOK)
	issue := dbfx.Issue(t, "stale CI wakeup", testutil.Cols{
		"project_id": project, "status": "in_review", "assignee_type": "agent", "assignee_id": worker,
	})
	dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id = $1", issue)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), issue)
	source := dbfx.Task(t, worker, testutil.Cols{
		"issue_id": issue, "runtime_id": runtime, "status": "completed", "workflow_step": "in_review",
	})
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	rule, err := svc.Create(ctx, parseUUID(issue), parseUUID(testUserID), parseUUID(source),
		service.WakeupInput{Kind: "at", AfterSeconds: 600, AgentID: worker, Instruction: "Check the build."})
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, "UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id = $1", rule.ID)
	if err := svc.TickWorkspaces(ctx, parseUUID(testWorkspaceID)); err != nil {
		t.Fatal(err)
	}
	run, _, _, raw := claimAgentInstructionsForTest(t, runtime)
	if run == "" {
		t.Fatalf("no wakeup run: %s", raw)
	}
	start := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+run+"/start", nil), "taskId", run)
	testutil.Call(t, testHandler.StartTask, start).Want(http.StatusOK)
	updateIssueForTest(t, issue, map[string]any{"status": "in_progress", "suppress_run": true}).Want(http.StatusOK)
	refusal := agentUpdateIssue(t, issue, worker, run, map[string]any{"status": review}).Want(http.StatusConflict).Map()
	if refusal["code"] != "workflow_step_moved" {
		t.Fatalf("unexpected refusal: %v", refusal)
	}

	const inst int64 = 8758019
	const head = "5afe0000000000000000000000000000000000a1"
	const newHead = "5afe0000000000000000000000000000000000a2"
	pr, err := testHandler.Queries.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: inst, RepoOwner: "acme", RepoName: "ci-handoff",
		PrNumber: 1, Title: "Fix", State: "draft", HeadSha: head,
		PrCreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, PrUpdatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, "DELETE FROM github_pull_request WHERE id = $1", pr.ID)
	dbfx.Cleanup(t, "DELETE FROM github_pull_request_check_run WHERE pr_id = $1", pr.ID)
	dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE pull_request_id = $1", pr.ID)
	dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id, pull_request_id) VALUES ($1, $2)", issue, pr.ID)
	type githubState struct {
		head, body, labels, verdict, conclusion string
		mergeable                               bool
	}
	clean := githubState{head: head, labels: "[]", verdict: "[]", conclusion: "success", mergeable: true}
	var state atomic.Value
	state.Store(clean)
	fixture, _ := newGitHubFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		current := state.Load().(githubState)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", inst):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"ghs_test","permissions":{"pull_requests":"read","checks":"read","statuses":"read","issues":"read"}}`)
		case r.URL.Path == "/repos/acme/ci-handoff/pulls/1":
			fmt.Fprintf(w, `{"head":{"sha":%q},"body":%q,"mergeable":%t,"mergeable_state":"draft","state":"open","draft":true,"merged":false,"labels":%s,"updated_at":"2026-09-25T02:00:01Z"}`, current.head, current.body, current.mergeable, current.labels)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":1,"head_sha":%q,"name":"build","status":"completed","conclusion":%q},{"id":2,"head_sha":%q,"name":"no-hold","status":"completed","conclusion":"failure"}]}`, current.head, current.conclusion, current.head)
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"total_count":0,"statuses":[]}`)
		case strings.HasSuffix(r.URL.Path, "/comments"):
			fmt.Fprint(w, current.verdict)
		case strings.HasSuffix(r.URL.Path, "/reviews"):
			fmt.Fprint(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	})
	_, key := generateTestRSAKeyPEM(t)
	oldRefresh := testHandler.PRRefresh
	manager := testHandler.newPRRefresh(ghsnapshot.NewClient("424242", key, "https://api.github.com", fixture))
	testHandler.PRRefresh = manager
	t.Cleanup(func() { testHandler.PRRefresh = oldRefresh })
	manager.Start(ctx)

	refresh := func(head string, after time.Time) time.Time {
		t.Helper()
		testHandler.triggerPRRefreshFromCIEvent(ctx, []byte(fmt.Sprintf(
			`{"installation":{"id":%d},"repository":{"name":"ci-handoff","owner":{"login":"acme"}},"check_run":{"head_sha":%q,"pull_requests":[{"number":1}]}}`, inst, head)))
		deadline := time.Now().Add(time.Minute)
		for time.Now().Before(deadline) {
			row, err := testHandler.Queries.GetGitHubPullRequestByID(ctx, pr.ID)
			if err != nil {
				t.Fatal(err)
			}
			if row.SnapshotFetchedAt.Time.After(after) {
				return row.SnapshotFetchedAt.Time
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("check webhook did not refresh snapshot")
		return time.Time{}
	}
	first := refresh(head, time.Time{})
	if got := issueStatusForTest(t, issue); got != "in_progress" {
		t.Fatalf("with wakeup still live, status = %s", got)
	}
	if reply := completeTaskViaHandler(t, run, "CI finished, but the old workflow step refused my update."); reply.Code != http.StatusOK {
		t.Fatalf("complete wakeup: HTTP %d %s", reply.Code, reply.Body)
	}
	ended, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(run))
	if err != nil || ended.Status != "completed" {
		t.Fatalf("wakeup status = %s, err = %v", ended.Status, err)
	}
	last := refresh(head, first)
	if got := issueStatusForTest(t, issue); got != review {
		t.Fatalf("after green CI and refused wakeup, status = %s, want %s", got, review)
	}
	var count int
	dbfx.QueryRow(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2
		AND workflow_step=$3 AND context->>'head_sha'=$4`, issue, reviewer, review, head).Scan(&count)
	if count != 1 {
		t.Fatalf("queued %d reviews for the head, want 1", count)
	}

	// Return the issue to build after the review. Duplicate webhooks for its
	// previous submission must not start a second reviewer.
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE issue_id=$1 AND agent_id=$2", issue, reviewer)
	updateIssueForTest(t, issue, map[string]any{
		"status": "in_progress", "assignee_type": "agent", "assignee_id": worker, "suppress_run": true,
	}).Want(http.StatusOK)
	last = refresh(head, last)
	last = refresh(head, last)
	if got := issueStatusForTest(t, issue); got != "in_progress" {
		t.Fatalf("replayed reviewed head: status = %s", got)
	}

	// Make a newer submission and replay the independent gates on its head.
	dbfx.Exec(t, "UPDATE github_pull_request SET head_sha=$2 WHERE id=$1", pr.ID, newHead)
	clean.head = newHead
	for _, tc := range []struct {
		name   string
		change func(*githubState)
	}{
		{"hold", func(s *githubState) { s.labels = `[{"name":"hold"}]` }},
		{"opt-out", func(s *githubState) { s.body = "<!-- multica:review-wip -->" }},
		{"verdict", func(s *githubState) {
			s.verdict = fmt.Sprintf(`[{"body":"Reviewer reviewed %s: CHANGES NEEDED","user":{"login":"re-cheese-dev[bot]"}}]`, s.head)
		}},
		{"red build", func(s *githubState) { s.conclusion = "failure" }},
		{"conflict", func(s *githubState) { s.mergeable = false }},
	} {
		current := clean
		tc.change(&current)
		state.Store(current)
		last = refresh(newHead, last)
		last = refresh(newHead, last)
		if got := issueStatusForTest(t, issue); got != "in_progress" {
			t.Fatalf("%s: moved issue to %s", tc.name, got)
		}
	}
	for _, status := range []string{"blocked", "cheese_decision", "done", "cancelled"} {
		dbfx.Exec(t, "UPDATE issue SET status=$2, revision=revision+1 WHERE id=$1", issue, status)
		state.Store(clean)
		last = refresh(newHead, last)
		last = refresh(newHead, last)
		if got := issueStatusForTest(t, issue); got != status {
			t.Fatalf("protected status %s moved to %s", status, got)
		}
	}
	dbfx.Exec(t, "UPDATE issue SET status='in_progress', revision=revision+1 WHERE id=$1", issue)
	last = refresh(newHead, last)
	refresh(newHead, last)
	if got := issueStatusForTest(t, issue); got != review {
		t.Fatalf("new eligible head: status = %s, want %s", got, review)
	}
}
