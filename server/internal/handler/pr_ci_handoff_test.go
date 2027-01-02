package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
)

// claimRetryHooks runs a push at a chosen point of the write that returns a
// claimed review to the queue. Each hook runs once.
type claimRetryHooks struct {
	txStarter
	beforeWrite  func()
	beforeCommit func(pgx.Tx)
}

func (s *claimRetryHooks) Begin(ctx context.Context) (pgx.Tx, error) {
	if hook := s.beforeWrite; hook != nil {
		s.beforeWrite = nil
		hook()
	}
	tx, err := s.txStarter.Begin(ctx)
	return claimRetryTx{tx, s}, err
}

type claimRetryTx struct {
	pgx.Tx
	hooks *claimRetryHooks
}

func (tx claimRetryTx) Commit(ctx context.Context) error {
	if hook := tx.hooks.beforeCommit; hook != nil {
		tx.hooks.beforeCommit = nil
		hook(tx.Tx)
	}
	return tx.Tx.Commit(ctx)
}

func TestPRCIHandoffAfterStaleWakeup(t *testing.T) {
	for _, terminal := range []string{"late CI", "fresh", "completed", "failed", "cancelled"} {
		t.Run(terminal, func(t *testing.T) { testPRCIHandoff(t, terminal) })
	}
}

func testPRCIHandoff(t *testing.T, terminal string) {
	ctx := t.Context()
	review := createTestCustomStatus(t, "agent_review", "started").Key
	project := createWorkflowTestProject(t, "CI handoff "+workflowTestSuffix())
	wf := createTestWorkflow(t, "CI handoff "+workflowTestSuffix(), "in_review", "in_progress", review)
	setProjectWorkflow(t, project, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	runtime := dbfx.Runtime(t, "build")
	worker := dbfx.Agent(t, "worker", runtime)
	reviewRuntime := dbfx.Runtime(t, "review")
	reviewer := dbfx.Agent(t, "reviewer", reviewRuntime)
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
	dbfx.Cleanup(t, "DELETE FROM pr_ci_review_delay WHERE pull_request_id = $1", pr.ID)
	dbfx.Cleanup(t, "DELETE FROM github_pull_request_check_run WHERE pr_id = $1", pr.ID)
	dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE pull_request_id = $1", pr.ID)
	dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id, pull_request_id) VALUES ($1, $2)", issue, pr.ID)
	type githubState struct {
		head, body, labels, verdict, conclusion, required, updated      string
		mergeable, protectionForbidden, checksForbidden, rulesForbidden bool
	}
	clean := githubState{head: head, labels: "[]", verdict: "[]", conclusion: "success", required: "build", mergeable: true, updated: time.Now().UTC().Format(time.RFC3339)}
	var state atomic.Value
	var reviewReads atomic.Int64
	var githubDelay atomic.Int64
	lateCI := terminal == "late CI"
	if lateCI {
		// RC-1153: the worker left the issue in build, and the checks
		// completed on the same draft head after the worker stopped.
		waiting := clean
		clean.required = ""
		waiting.required, waiting.conclusion = "", ""
		state.Store(waiting)
	} else {
		state.Store(clean)
	}
	fixture, _ := newGitHubFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if delay := time.Duration(githubDelay.Load()); delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
		}
		current := state.Load().(githubState)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", inst):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"ghs_test","permissions":{"pull_requests":"read","checks":"read","statuses":"read","issues":"read"}}`)
		case r.URL.Path == "/repos/acme/ci-handoff/pulls/1":
			fmt.Fprintf(w, `{"head":{"sha":%q},"base":{"ref":"main"},"body":%q,"mergeable":%t,"mergeable_state":"draft","state":"open","draft":true,"merged":false,"labels":%s,"updated_at":%q}`, current.head, current.body, current.mergeable, current.labels, current.updated)
		case strings.HasSuffix(r.URL.Path, "/check-runs") && current.checksForbidden:
			w.WriteHeader(http.StatusForbidden)
		case strings.HasSuffix(r.URL.Path, "/check-runs") && current.conclusion == "":
			fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":1,"head_sha":%q,"name":"build","status":"completed","conclusion":%q},{"id":2,"head_sha":%q,"name":"no-hold","status":"completed","conclusion":"failure"}]}`, current.head, current.conclusion, current.head)
		case strings.HasSuffix(r.URL.Path, "/rules/branches/main") && current.rulesForbidden:
			w.WriteHeader(http.StatusForbidden)
		case strings.HasSuffix(r.URL.Path, "/rules/branches/main") && current.required == "":
			fmt.Fprint(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/rules/branches/main"):
			fmt.Fprintf(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":%q},{"context":"agent-review"}]}}]`, current.required)
		case strings.HasSuffix(r.URL.Path, "/branches/main") && current.protectionForbidden:
			w.WriteHeader(http.StatusForbidden)
		case strings.HasSuffix(r.URL.Path, "/branches/main"):
			fmt.Fprint(w, `{"protection":{"required_status_checks":{"contexts":[],"checks":[]}}}`)
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"total_count":0,"statuses":[]}`)
		case strings.HasSuffix(r.URL.Path, "/comments"):
			fmt.Fprint(w, current.verdict)
		case strings.HasSuffix(r.URL.Path, "/reviews"):
			reviewReads.Add(1)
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
	refreshed := make(chan struct{}, 1)
	manager.SetOnRefreshed(func(ctx context.Context, id pgtype.UUID, unavailable bool) {
		testHandler.reviewIssuesForCISnapshot(ctx, id, unavailable)
		if id == pr.ID {
			select {
			case refreshed <- struct{}{}:
			case <-ctx.Done():
			}
		}
	})
	manager.Start(ctx)
	waitForHandoff := func() {
		t.Helper()
		select {
		case <-refreshed:
		case <-time.After(time.Minute):
			t.Fatal("PR refresh did not finish the handoff callback")
		}
	}
	refresh := func(head string) {
		t.Helper()
		testHandler.triggerPRRefreshFromCIEvent(ctx, []byte(fmt.Sprintf(
			`{"installation":{"id":%d},"repository":{"name":"ci-handoff","owner":{"login":"acme"}},"check_run":{"head_sha":%q,"pull_requests":[{"number":1}]}}`, inst, head)))
		waitForHandoff()
	}
	refresh(head)
	if got := issueStatusForTest(t, issue); got != "in_progress" {
		t.Fatalf("with wakeup still live, status = %s", got)
	}
	if terminal != "fresh" && !lateCI {
		dbfx.Exec(t, "UPDATE github_pull_request SET snapshot_fetched_at=now() - interval '31 minutes' WHERE id=$1", pr.ID)
	}
	wantTerminal := terminal
	switch terminal {
	case "failed":
		req := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+run+"/fail", map[string]any{
			"error": "build agent failed", "failure_reason": "test_failure",
		}), "taskId", run)
		testutil.Call(t, testHandler.FailTask, req).Want(http.StatusOK)
	case "cancelled":
		req := withURLParams(newRequest("POST", "/api/issues/"+issue+"/tasks/"+run+"/cancel", nil), "id", issue, "taskId", run)
		testutil.Call(t, testHandler.CancelTask, req).Want(http.StatusOK)
	default:
		wantTerminal = "completed"
		if reply := completeTaskViaHandler(t, run, "The old workflow step refused my update."); reply.Code != http.StatusOK {
			t.Fatalf("complete wakeup: HTTP %d %s", reply.Code, reply.Body)
		}
	}
	ended, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(run))
	if err != nil || ended.Status != wantTerminal {
		t.Fatalf("wakeup status = %s, want %s, err = %v", ended.Status, wantTerminal, err)
	}
	if lateCI {
		if got := issueStatusForTest(t, issue); got != "in_progress" {
			t.Fatalf("before any CI result, status = %s, want in_progress", got)
		}
		state.Store(clean)
		// GitHub can omit pull_requests from a check-run event. The
		// handler must resolve the current head to the linked draft.
		testHandler.triggerPRRefreshFromCIEvent(ctx, []byte(fmt.Sprintf(
			`{"installation":{"id":%d},"repository":{"name":"ci-handoff","owner":{"login":"acme"}},"check_run":{"head_sha":%q,"pull_requests":[]}}`, inst, head)))
		waitForHandoff()
	} else if terminal != "fresh" {
		waitForHandoff() // No webhook after the run ended.
	}
	if got := issueStatusForTest(t, issue); got != review {
		t.Fatalf("after green CI and refused wakeup, status = %s, want %s", got, review)
	}
	var count int
	dbfx.QueryRow(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2
		AND workflow_step=$3 AND context->>'head_sha'=$4`, issue, reviewer, review, head).Scan(&count)
	if count != 1 {
		t.Fatalf("queued %d reviews for the head, want 1", count)
	}

	if terminal != "fresh" {
		return
	}

	// Return the issue to build after the review. Duplicate webhooks for its
	// previous submission must not start a second reviewer.
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE issue_id=$1 AND agent_id=$2", issue, reviewer)
	updateIssueForTest(t, issue, map[string]any{
		"status": "in_progress", "assignee_type": "agent", "assignee_id": worker, "suppress_run": true,
	}).Want(http.StatusOK)
	reads := reviewReads.Load()
	refresh(head)
	refresh(head)
	if reviewReads.Load() != reads {
		t.Fatal("replayed head reread GitHub reviews despite an existing handoff receipt")
	}
	if got := issueStatusForTest(t, issue); got != "in_progress" {
		t.Fatalf("replayed reviewed head: status = %s", got)
	}

	// Make a newer submission and replay the independent gates on its head.
	dbfx.Exec(t, "UPDATE github_pull_request SET head_sha=$2 WHERE id=$1", pr.ID, newHead)
	clean.head = newHead
	delayed := obsmetrics.ReviewCI.WithLabelValues("delayed")
	beforeDelay := promtest.ToFloat64(delayed)
	for _, tc := range []struct {
		name   string
		change func(*githubState)
	}{
		{"hold", func(s *githubState) { s.labels = `[{"name":"hold"}]` }},
		{"opt-out", func(s *githubState) { s.body = "<!-- multica:review-wip -->" }},
		{"verdict", func(s *githubState) {
			s.verdict = fmt.Sprintf(`[{"body":"Reviewer reviewed %s: CHANGES NEEDED","user":{"login":"re-cheese-dev[bot]"}}]`, s.head)
		}},
		{"unfinished build", func(s *githubState) { s.conclusion = "" }},
		{"missing required check", func(s *githubState) { s.required = "fork-size" }},
		{"red build", func(s *githubState) { s.conclusion = "failure" }},
		{"conflict", func(s *githubState) { s.mergeable = false }},
	} {
		current := clean
		tc.change(&current)
		state.Store(current)
		refresh(newHead)
		if got := issueStatusForTest(t, issue); got != "in_progress" {
			t.Fatalf("%s: moved issue to %s", tc.name, got)
		}
		if tc.name == "unfinished build" {
			refresh(newHead)
			if got := promtest.ToFloat64(delayed) - beforeDelay; got != 1 {
				t.Fatalf("unfinished CI and replay counted %v delays, want 1", got)
			}
		}
	}
	if got := promtest.ToFloat64(delayed) - beforeDelay; got != 1 {
		t.Fatalf("red CI on the same head counted %v total delays, want 1", got)
	}
	for _, status := range []string{"blocked", "cheese_decision", "done", "cancelled"} {
		dbfx.Exec(t, "UPDATE issue SET status=$2, revision=revision+1 WHERE id=$1", issue, status)
		state.Store(clean)
		refresh(newHead)
		if got := issueStatusForTest(t, issue); got != status {
			t.Fatalf("protected status %s moved to %s", status, got)
		}
	}
	t.Run("timeout before a reviewer is queued", func(t *testing.T) {
		id := dbfx.Issue(t, "CI timeout", testutil.Cols{"project_id": project, "status": "in_progress", "assignee_type": "agent", "assignee_id": worker})
		dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), id)
		dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE issue_id=$1", id)
		dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id,pull_request_id) VALUES ($1,$2)", id, pr.ID)
		red := clean
		red.conclusion = "failure"
		state.Store(red)
		refresh(newHead)
		dbfx.Exec(t, "UPDATE github_pull_request SET pr_updated_at=now()-interval '31 minutes' WHERE id=$1", pr.ID)
		red.checksForbidden = true
		state.Store(red)
		refresh(newHead)
		manager.Enqueue(inst, "acme", "ci-handoff", 1)
		waitForHandoff()
		var authorRuns, reviewRuns int
		dbfx.QueryRow(t, "SELECT count(*) FILTER (WHERE agent_id=$2),count(*) FILTER (WHERE agent_id=$3) FROM agent_task_queue WHERE issue_id=$1", id, worker, reviewer).Scan(&authorRuns, &reviewRuns)
		if authorRuns != 1 || reviewRuns != 0 {
			t.Fatalf("CI timeout queued %d author and %d reviewer runs, want 1 and 0", authorRuns, reviewRuns)
		}
		dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed' WHERE issue_id=$1", id)
		manager.Enqueue(inst, "acme", "ci-handoff", 1)
		waitForHandoff()
		dbfx.QueryRow(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", id).Scan(&authorRuns)
		if authorRuns != 1 {
			t.Fatalf("timeout replay queued another task: %d runs", authorRuns)
		}
		if got := promtest.ToFloat64(delayed) - beforeDelay; got != 1 {
			t.Fatalf("timeout on the same head counted %v total delays, want 1", got)
		}
		state.Store(clean)
		refresh(newHead)
		if got := issueStatusForTest(t, id); got != review {
			t.Fatalf("green head did not hand off after timeout: status=%s", got)
		}
	})
	waitForClaimCI := func(t *testing.T, issueID string) {
		t.Helper()
		// The fixture switches responses even when the stored snapshot is
		// unchanged or a refresh is coalesced with the previous fixture.
		dbfx.Exec(t, "UPDATE github_pull_request SET updated_at=clock_timestamp() WHERE id=$1", pr.ID)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			prs, err := testHandler.Queries.ListPullRequestsByIssue(ctx, parseUUID(issueID))
			if err != nil || len(prs) != 1 {
				t.Fatalf("expected one linked PR, got %d: %v", len(prs), err)
			}
			if _, pending := testHandler.lookupClaimReviewCI(prs[0]); !pending {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("claim CI lookup did not finish")
	}
	t.Run("aged red review without a branch match hands back", func(t *testing.T) {
		t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
		id := dbfx.Issue(t, "Red review without a matching author branch", testutil.Cols{
			"project_id": project, "status": review, "assignee_type": "agent", "assignee_id": reviewer,
		})
		dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), id)
		dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE issue_id=$1", id)
		dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id,pull_request_id) VALUES ($1,$2)", id, pr.ID)
		dbfx.Task(t, worker, testutil.Cols{"issue_id": id, "runtime_id": runtime, "status": "completed",
			"workflow_step": "in_progress", "started_at": time.Now(), "branch_name": "agent/another-branch"})
		dbfx.Exec(t, "UPDATE github_pull_request SET branch='agent/no-matching-author' WHERE id=$1", pr.ID)
		t.Cleanup(func() {
			dbfx.Exec(t, "UPDATE github_pull_request SET branch=NULL WHERE id=$1", pr.ID)
		})
		red := clean
		red.conclusion = "failure"
		state.Store(red)
		refresh(newHead)
		row, err := testHandler.Queries.GetIssue(ctx, parseUUID(id))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := testHandler.TaskService.EnqueueTaskForWorkflowHandoff(ctx, row, "", service.RunActor{}); err != nil {
			t.Fatal(err)
		}
		claimRedReview := func(age string) {
			t.Helper()
			dbfx.Exec(t, "UPDATE agent_task_queue SET created_at=now()-$3::interval, not_before=now() WHERE issue_id=$1 AND agent_id=$2 AND status='queued'", id, reviewer, age)
			waitForClaimCI(t, id)
			if task, _, _, _ := claimAgentInstructionsForTest(t, reviewRuntime); task != "" {
				t.Fatal("red CI dispatched a reviewer")
			}
		}
		for _, tc := range []struct {
			age  string
			want int
		}{{"29 minutes", 0}, {"31 minutes", 1}} {
			claimRedReview(tc.age)
			var sent int
			dbfx.QueryRow(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND handoff_note=$3",
				id, worker, reviewCITimeoutNote(pr.PrNumber, newHead)).Scan(&sent)
			if sent != tc.want {
				t.Fatalf("after %s queued %d author hand-backs, want %d", tc.age, sent, tc.want)
			}
		}
	})
	if lateCI {
		t.Run("red handback respects shared Stop history", func(t *testing.T) {
			const branch = "agent/recovery-test"
			id := dbfx.Issue(t, "Red review Stop", testutil.Cols{
				"project_id": project, "status": review, "assignee_type": "agent", "assignee_id": reviewer,
			})
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), id)
			dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE issue_id=$1", id)
			dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id,pull_request_id) VALUES ($1,$2)", id, pr.ID)
			dbfx.Exec(t, "UPDATE github_pull_request SET branch=$2 WHERE id=$1", pr.ID, branch)
			t.Cleanup(func() { dbfx.Exec(t, "UPDATE github_pull_request SET branch=NULL WHERE id=$1", pr.ID) })
			dbfx.Task(t, worker, testutil.Cols{"issue_id": id, "runtime_id": runtime, "status": "completed",
				"workflow_step": "in_progress", "started_at": time.Now(), "branch_name": branch})
			row, err := testHandler.Queries.GetIssue(ctx, parseUUID(id))
			if err != nil {
				t.Fatal(err)
			}
			prs, err := testHandler.Queries.ListPullRequestsByIssue(ctx, row.ID)
			if err != nil || len(prs) != 1 {
				t.Fatalf("linked PR: %v, %v", prs, err)
			}
			note := reviewCITimeoutNote(prs[0].PrNumber, prs[0].HeadSha)
			dbfx.ExerciseRecoveryStops(t, id, worker, runtime, nil, func(t *testing.T, allow bool) {
				dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id=$1 AND handoff_note=$2"), id, note)
				sent, err := testHandler.returnRedReviewToAuthor(t.Context(), row, prs[0], db.AgentTaskQueue{
					AgentID: parseUUID(reviewer), OriginatorUserID: parseUUID(testUserID),
				})
				if (allow && (!sent || err != nil)) || (!allow && (sent || !errors.Is(err, errRecoveryStopped))) {
					t.Fatalf("red handback sent=%t, err=%v, want allowed=%t", sent, err, allow)
				}
			})
		})
	}
	t.Run("manual transition waits", func(t *testing.T) {
		red := clean
		red.conclusion = "failure"
		state.Store(red)
		refresh(newHead)
		updateIssueForTest(t, issue, map[string]any{"status": review}).Want(http.StatusOK)
		const authorBranch = "agent/rc-1469"
		dbfx.Task(t, worker, testutil.Cols{"issue_id": issue, "runtime_id": runtime, "status": "completed",
			"workflow_step": "in_progress", "started_at": time.Now(), "branch_name": authorBranch})
		if terminal == "fresh" {
			t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
			dbfx.Exec(t, "UPDATE github_pull_request SET branch=$2 WHERE id=$1", pr.ID, authorBranch)
		} else {
			dbfx.Exec(t, "UPDATE agent_task_queue SET created_at=now()-interval '31 minutes' WHERE issue_id=$1 AND agent_id=$2 AND status='queued'", issue, reviewer)
		}
		waitForClaimCI(t, issue)
		before := promtest.ToFloat64(obsmetrics.ReviewCI.WithLabelValues("delayed"))
		if task, _, _, _ := claimAgentInstructionsForTest(t, reviewRuntime); task != "" {
			t.Fatal("manual transition dispatched a reviewer on red CI")
		}
		if got := promtest.ToFloat64(obsmetrics.ReviewCI.WithLabelValues("delayed")); got != before+1 {
			t.Fatalf("delayed count changed by %v, want 1", got-before)
		}
		var loggedHead string
		dbfx.QueryRow(t, "SELECT COALESCE(context->>'review_ci_logged_red_head','') FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND status='queued'", issue, reviewer).Scan(&loggedHead)
		if loggedHead != newHead {
			t.Fatalf("red CI diagnostic recorded head %q, want %q", loggedHead, newHead)
		}
		var authorNotified bool
		dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND handoff_note LIKE 'Review is waiting%')", issue, worker).Scan(&authorNotified)
		if !authorNotified {
			t.Fatal("the author agent did not get the CI hand-back")
		}
		state.Store(clean)
		refresh(newHead)
		dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=now() WHERE issue_id=$1 AND agent_id=$2 AND status='queued'", issue, reviewer)
		waitForClaimCI(t, issue)
		task, _, _, raw := claimAgentInstructionsForTest(t, reviewRuntime)
		if task == "" {
			t.Fatalf("green head did not release review: %s", raw)
		}
		startReview := func(id string, want int) {
			t.Helper()
			req := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+id+"/start", nil), "taskId", id)
			testutil.Call(t, testHandler.StartTask, req).Want(want)
		}
		state.Store(red)
		refresh(newHead)
		waitForClaimCI(t, issue)
		startReview(task, http.StatusConflict)
		state.Store(clean)
		refresh(newHead)
		dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=now() WHERE id=$1", task)
		waitForClaimCI(t, issue)
		reclaimed, _, _, raw := claimAgentInstructionsForTest(t, reviewRuntime)
		if reclaimed != task {
			t.Fatalf("expected the same review to resume: %s", raw)
		}
		expireGrant := func(id string) {
			dbfx.Exec(t, "UPDATE agent_task_queue SET context=context || '{\"review_ci_valid_until\":1}' WHERE id=$1", id)
		}
		state.Store(red) // no refresh: only a live check at start can see it
		expireGrant(task)
		startReview(task, http.StatusConflict)
		state.Store(clean)
		dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=now() WHERE id=$1", task)
		waitForClaimCI(t, issue)
		if reclaimed, _, _, raw := claimAgentInstructionsForTest(t, reviewRuntime); reclaimed != task {
			t.Fatalf("expected the same review to resume after a late red start: %s", raw)
		}
		waitReq := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+task+"/wait-local-directory", nil), "taskId", task)
		testutil.Call(t, testHandler.MarkTaskWaitingLocalDirectory, waitReq).Want(http.StatusOK)
		startReview(task, http.StatusOK)
		if reply := completeTaskViaHandler(t, task, "Reviewed."); reply.Code != http.StatusOK {
			t.Fatalf("complete review: HTTP %d %s", reply.Code, reply.Body)
		}
		submission, err := testHandler.Queries.GetIssue(ctx, parseUUID(issue))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := testHandler.TaskService.EnqueueTaskForIssue(ctx, submission); err != nil {
			t.Fatal(err)
		}
		if duplicate, _, _, _ := claimAgentInstructionsForTest(t, reviewRuntime); duplicate != "" {
			t.Fatal("a second automatic review claimed the same head")
		}
	})
	if terminal == "fresh" {
		t.Run("slow GitHub leaves the next batch claim runnable", func(t *testing.T) {
			reviewIssue := dbfx.Issue(t, "Slow review", testutil.Cols{"project_id": project, "status": review})
			dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE issue_id=$1", reviewIssue)
			dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id,pull_request_id) VALUES ($1,$2)", reviewIssue, pr.ID)
			first := dbfx.Task(t, reviewer, testutil.Cols{
				"issue_id": reviewIssue, "runtime_id": reviewRuntime, "created_at": time.Now().Add(-12 * time.Minute),
				"context": `{"review_ci_delayed":true,"review_ci_unavailable":true}`,
			})
			nextIssue := dbfx.Issue(t, "Unrelated queued work", nil)
			next := dbfx.Task(t, reviewer, testutil.Cols{"issue_id": nextIssue, "runtime_id": reviewRuntime})
			dbfx.Exec(t, "UPDATE agent_runtime SET daemon_id=$2 WHERE id=$1", reviewRuntime, batchClaimTestDaemonID)
			current := clean
			current.head = newHead
			state.Store(current)
			dbfx.Exec(t, "UPDATE github_pull_request SET updated_at=clock_timestamp() WHERE id=$1", pr.ID)
			h := newTaskTestHandler()
			h.PRRefresh = manager
			wakeups := &recordingTaskWakeup{}
			h.TaskService.Wakeup = wakeups
			var queuedEvents atomic.Int32
			h.Bus.Subscribe(protocol.EventTaskQueued, func(e events.Event) {
				if e.TaskID == first {
					queuedEvents.Add(1)
				}
			})
			githubDelay.Store(int64(450 * time.Millisecond))
			defer githubDelay.Store(0)
			poll := func() []AgentTaskResponse {
				t.Helper()
				body := map[string]any{"daemon_id": batchClaimTestDaemonID, "runtime_ids": []string{reviewRuntime}, "max_tasks": 1, "held_task_ids": []string{}}
				req := newOwnerDaemonRequest("POST", "/api/daemon/tasks/claim", body)
				reply := testutil.Call(t, h.ClaimTasksByRuntime, req).Want(http.StatusOK)
				var result struct{ Tasks []AgentTaskResponse }
				if err := json.Unmarshal(reply.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				return result.Tasks
			}
			if got := poll(); len(got) != 0 {
				t.Fatalf("slow review was dispatched or bypassed: %+v", got)
			}
			var status string
			var delayed bool
			dbfx.QueryRow(t, "SELECT status, COALESCE(not_before > now(),false) FROM agent_task_queue WHERE id=$1", first).Scan(&status, &delayed)
			if status != "queued" || !delayed {
				t.Errorf("slow review status=%s delayed=%t, want queued with a future not_before", status, delayed)
			}
			var unavailable bool
			dbfx.QueryRow(t, `SELECT context->'review_ci_unavailable' = 'true'::jsonb FROM agent_task_queue WHERE id=$1`, first).Scan(&unavailable)
			if !unavailable {
				t.Error("pending CI lookup cleared the previous unavailable result")
			}
			var agentStatus string
			dbfx.QueryRow(t, "SELECT status FROM agent WHERE id=$1", reviewer).Scan(&agentStatus)
			if got := queuedEvents.Load(); got != 1 || agentStatus != "idle" {
				t.Errorf("after requeue, queued events=%d agent status=%s, want one event and idle", got, agentStatus)
			}
			if got := poll(); len(got) != 1 || got[0].ID != next {
				t.Fatalf("next poll did not deliver the unrelated run: %+v", got)
			}
			req := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+next+"/start", nil), "taskId", next)
			testutil.Call(t, testHandler.StartTask, req).Want(http.StatusOK)
			if reply := completeTaskViaHandler(t, next, "Finished."); reply.Code != http.StatusOK {
				t.Fatalf("complete unrelated run: HTTP %d %s", reply.Code, reply.Body)
			}
			// An idle daemon polls minutes apart. Only the finished lookup may
			// make this task due again.
			dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=now()+interval '1 hour' WHERE id=$1", first)
			deadline := time.Now().Add(16 * time.Second)
			for !wakeups.woke(reviewRuntime) {
				if time.Now().After(deadline) {
					t.Fatal("finished CI lookup did not wake the review runtime")
				}
				time.Sleep(25 * time.Millisecond)
			}
			// The green result must outlive that safety poll.
			h.reviewClaimLookups.mu.Lock()
			result := h.reviewClaimLookups.results[reviewClaimLookupKey{prID: pr.ID, head: newHead}]
			h.reviewClaimLookups.mu.Unlock()
			if !result.ready || time.Until(result.expiresAt) <= 3*time.Minute {
				t.Errorf("green result ready=%t expires in %s, want more than the 3m poll", result.ready, time.Until(result.expiresAt))
			}
			for time.Now().Before(deadline) {
				if got := poll(); len(got) == 1 && got[0].ID == first {
					req := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+first+"/start", nil), "taskId", first)
					otherBackend := *h
					otherBackend.reviewClaimLookups = &reviewClaimLookups{}
					// Slow preparation: the grant is gone by the time of start.
					dbfx.Exec(t, "UPDATE agent_task_queue SET context=context || '{\"review_ci_valid_until\":1}' WHERE id=$1", first)
					testutil.Call(t, otherBackend.StartTask, req).Want(http.StatusOK)
					if reply := completeTaskViaHandler(t, first, "Reviewed."); reply.Code != http.StatusOK {
						t.Fatalf("complete slow review: HTTP %d %s", reply.Code, reply.Body)
					}
					return
				}
				time.Sleep(250 * time.Millisecond)
			}
			t.Fatal("review with healthy but slow GitHub never started")
		})
		t.Run("queue wait names what the latest lookup found", func(t *testing.T) {
			id := dbfx.Issue(t, "Queue wait reason", testutil.Cols{"project_id": project, "status": review})
			dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE issue_id=$1", id)
			dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id,pull_request_id) VALUES ($1,$2)", id, pr.ID)
			queued := dbfx.Task(t, reviewer, testutil.Cols{"issue_id": id, "runtime_id": reviewRuntime, "context": `{"review_ci_delayed":true,
				"review_ci_unavailable":true,"claim_source_error":"load review CI: context deadline exceeded","claim_source_failures":2}`})
			for _, tc := range []struct {
				name, want string
				change     func(*githubState)
			}{
				{"timeout, then checks are pending", "review_checks", func(s *githubState) { s.conclusion = "" }},
				{"conflict with green checks", "review_conflict", func(s *githubState) { s.mergeable = false }},
				{"conflict resolved, checks are pending", "review_checks", func(s *githubState) { s.conclusion = "" }},
				{"conflict again", "review_conflict", func(s *githubState) { s.mergeable = false }},
			} {
				current := clean
				tc.change(&current)
				state.Store(current)
				dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=NULL WHERE id=$1", queued)
				waitForClaimCI(t, id)
				if claimed, _, _, _ := claimAgentInstructionsForTest(t, reviewRuntime); claimed != "" {
					t.Fatalf("%s: claimed %s, want no review", tc.name, claimed)
				}
				row, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(queued))
				if err != nil {
					t.Fatal(err)
				}
				if wait := taskQueueWaitFrom(row); wait == nil || wait.Reason != tc.want || wait.Attempts != 0 || wait.NextTryAt == "" {
					t.Errorf("%s: wait = %+v, want %s with a next try and no failed attempts; context %s", tc.name, wait, tc.want, row.Context)
				}
			}

			wantReason := func(when, want string) {
				t.Helper()
				row, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(queued))
				if err != nil {
					t.Fatal(err)
				}
				if wait := taskQueueWaitFrom(row); wait == nil || wait.Reason != want {
					t.Errorf("%s: wait = %+v, want %s; context %s", when, wait, want, row.Context)
				}
			}
			claimWhilePending := func() {
				t.Helper()
				dbfx.Exec(t, "UPDATE github_pull_request SET updated_at=clock_timestamp() WHERE id=$1", pr.ID)
				dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=NULL WHERE id=$1", queued)
				if claimed, _, _, _ := claimAgentInstructionsForTest(t, reviewRuntime); claimed != "" {
					t.Fatalf("claimed %s while the lookup is pending", claimed)
				}
			}
			githubDelay.Store(int64(2 * time.Second))
			defer githubDelay.Store(0)
			claimWhilePending()
			wantReason("lookup pending on the same head", "review_conflict")

			const pushed = "5afe0000000000000000000000000000000000a3"
			defer dbfx.Exec(t, "UPDATE github_pull_request SET head_sha=$2, pr_updated_at=$3 WHERE id=$1", pr.ID, clean.head, pr.PrUpdatedAt)
			var push ghPullRequestPayload
			push.Action, push.Repository.Name, push.Repository.Owner.Login = "synchronize", "ci-handoff", "acme"
			push.PullRequest.Number, push.PullRequest.Title, push.PullRequest.State, push.PullRequest.Draft = 1, "Fix", "open", true
			push.PullRequest.Head.SHA, push.PullRequest.UpdatedAt = pushed, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			testHandler.mirrorPullRequestForWorkspace(ctx, parseUUID(testWorkspaceID), inst, &push, prLinkPolicy{indeterminate: true})
			wantReason("pushed, before the next claim", "review_checks")

			claimWhilePending()
			wantReason("first lookup pending on the pushed head", "review_checks")
		})
		t.Run("a claim on the old head cannot name its conflict after a push", func(t *testing.T) {
			id := dbfx.Issue(t, "Old claim after a push", testutil.Cols{"project_id": project, "status": review})
			dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE issue_id=$1", id)
			dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id,pull_request_id) VALUES ($1,$2)", id, pr.ID)
			queued := dbfx.Task(t, reviewer, testutil.Cols{"issue_id": id, "runtime_id": reviewRuntime})
			defer dbfx.Exec(t, "UPDATE github_pull_request SET head_sha=$2, pr_updated_at=$3 WHERE id=$1", pr.ID, clean.head, pr.PrUpdatedAt)
			stored := func() (status, conflict string) {
				dbfx.QueryRow(t, "SELECT status, COALESCE(context->>'review_ci_conflict_head','') FROM agent_task_queue WHERE id=$1", queued).Scan(&status, &conflict)
				return status, conflict
			}
			// What a client that refetches on each queue event gets to see.
			var mu sync.Mutex
			var published []string
			testHandler.Bus.Subscribe(protocol.EventTaskQueued, func(e events.Event) {
				if e.TaskID != queued {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				_, conflict := stored()
				published = append(published, conflict)
			})
			pushes := 0
			push := func() {
				pushes++
				var p ghPullRequestPayload
				p.Action, p.Repository.Name, p.Repository.Owner.Login = "synchronize", "ci-handoff", "acme"
				p.PullRequest.Number, p.PullRequest.Title, p.PullRequest.State, p.PullRequest.Draft = 1, "Fix", "open", true
				p.PullRequest.Head.SHA = "5afe0000000000000000000000000000000000a4"
				p.PullRequest.UpdatedAt = time.Now().Add(time.Duration(pushes+1) * time.Hour).UTC().Format(time.RFC3339)
				testHandler.mirrorPullRequestForWorkspace(ctx, parseUUID(testWorkspaceID), inst, &p, prLinkPolicy{indeterminate: true})
			}
			conflicting := clean
			conflicting.mergeable = false
			for _, tc := range []struct {
				name, before string // before is the conflict stored by an earlier wait
				// A claim that commits before the push may publish a conflict that is
				// still true. The push then publishes again.
				trueAtFirst bool
				hooks       func(done chan struct{}, cancelRequest func()) claimRetryHooks
			}{
				{"push before the old claim writes", clean.head, false, func(done chan struct{}, cancelRequest func()) claimRetryHooks {
					return claimRetryHooks{beforeWrite: func() {
						defer close(done)
						push()
						cancelRequest()
						if status, conflict := stored(); status != "dispatched" || conflict != "" {
							t.Errorf("after the push: status=%s conflict=%q, want a claimed review without one", status, conflict)
						}
					}}
				}},
				{"push while the old claim commits", "", true, func(done chan struct{}, _ func()) claimRetryHooks {
					return claimRetryHooks{beforeCommit: func(tx pgx.Tx) {
						go func() { defer close(done); push() }()
						// The push must wait for this claim, or it cannot clean up after it.
						for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) {
							select {
							case <-done:
								return
							default:
							}
							dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)))", tx.Conn().PgConn().PID()).Scan(&waiting)
						}
					}}
				}},
			} {
				state.Store(conflicting)
				dbfx.Exec(t, "UPDATE github_pull_request SET head_sha=$2, pr_updated_at=$3 WHERE id=$1", pr.ID, clean.head, pr.PrUpdatedAt)
				dbfx.Exec(t, `UPDATE agent_task_queue SET not_before=NULL,
					context=jsonb_build_object('review_ci_delayed',true,'review_ci_conflict_head',$2::text) WHERE id=$1`, queued, tc.before)
				waitForClaimCI(t, id)
				mu.Lock()
				published = nil
				mu.Unlock()
				done := make(chan struct{})
				req := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/runtimes/"+reviewRuntime+"/tasks/claim", nil), "runtimeId", reviewRuntime)
				request, cancelRequest := context.WithCancel(req.Context())
				hooks := tc.hooks(done, cancelRequest)
				hooks.txStarter = testHandler.TxStarter
				h := *testHandler
				h.TxStarter = &hooks
				h.ClaimTaskByRuntime(httptest.NewRecorder(), req.WithContext(request))
				cancelRequest()
				select {
				case <-done:
				case <-time.After(time.Minute):
					t.Fatalf("%s: the claim never reached the push", tc.name)
				}
				if status, conflict := stored(); status != "queued" || conflict != "" {
					t.Errorf("%s: status=%s conflict=%q, want a queued review without one", tc.name, status, conflict)
				}
				mu.Lock()
				seen := published
				if tc.trueAtFirst && len(seen) > 0 {
					seen = seen[len(seen)-1:]
				}
				if len(seen) == 0 || strings.Join(seen, "") != "" {
					t.Errorf("%s: published conflicts %q, want no old one", tc.name, published)
				}
				mu.Unlock()
			}

			dbfx.Exec(t, "UPDATE agent_task_queue SET context=context || jsonb_build_object('review_ci_conflict_head',$2::text) WHERE id=$1", queued, clean.head)
			gone, cancel := context.WithCancel(ctx)
			cancel()
			testHandler.clearOldReviewConflicts(gone, pr.ID)
			if _, conflict := stored(); conflict != "" {
				t.Errorf("a cancelled push request left the conflict of %s", conflict)
			}
		})
	}
	for _, mode := range []string{
		"agent mention", "wakeup", "agent rerun", "human mention", "human rerun",
		"plain OpsReview mention on red", "member comment on red", "completed head then OpsReview mention",
		"completed head then hand-back", "completed head then reviewer wakeup", "rules 403 with no build", "no CI", "protection forbidden",
		"checks unavailable", "stale red and checks unavailable", "timeout retry", "follow-up",
	} {
		t.Run(mode, func(t *testing.T) {
			id := dbfx.Issue(t, mode, testutil.Cols{"project_id": project, "status": review, "assignee_type": "agent", "assignee_id": reviewer})
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), id)
			dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE issue_id=$1", id)
			dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id,pull_request_id) VALUES ($1,$2)", id, pr.ID)
			row, err := testHandler.Queries.GetIssue(ctx, parseUUID(id))
			if err != nil {
				t.Fatal(err)
			}
			red := clean
			red.conclusion = "failure"
			current := red
			switch mode {
			case "no CI":
				current = clean
				current.conclusion, current.required = "", ""
			case "protection forbidden":
				current = clean
				current.protectionForbidden = true
			case "rules 403 with no build":
				current.conclusion, current.rulesForbidden = "", true
			case "checks unavailable", "timeout retry", "follow-up", "completed head then hand-back", "completed head then reviewer wakeup":
				current = clean
			}
			if strings.HasPrefix(mode, "completed head then") {
				dbfx.Task(t, reviewer, testutil.Cols{
					"issue_id": id, "runtime_id": reviewRuntime, "status": "completed",
					"workflow_step": review, "started_at": time.Now(), "context": fmt.Sprintf(`{"head_sha":%q}`, newHead),
				})
			}
			state.Store(current)
			refresh(newHead)
			if mode == "human mention" {
				// A trailing callback from the previous fixture can arrive before
				// the refresh requested above. The override reads the stored CI.
				timeout := time.NewTimer(time.Minute)
				defer timeout.Stop()
				for {
					prs, err := testHandler.Queries.ListPullRequestsByIssue(ctx, row.ID)
					if err != nil || len(prs) != 1 {
						t.Fatalf("expected one linked PR, got %d: %v", len(prs), err)
					}
					if testHandler.storedReviewWasRed(ctx, prs[0]) {
						break
					}
					select {
					case <-refreshed:
					case <-timeout.C:
						t.Fatal("red CI snapshot was not stored for the new head")
					}
				}
			}
			if mode == "stale red and checks unavailable" {
				dbfx.Exec(t, "UPDATE github_pull_request SET snapshot_fetched_at=now()-interval '31 minutes' WHERE id=$1", pr.ID)
			}
			if mode == "checks unavailable" || mode == "stale red and checks unavailable" {
				current.checksForbidden = true
				state.Store(current)
			}
			switch mode {
			case "wakeup", "completed head then reviewer wakeup":
				dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", id)
				rule, err := svc.Create(ctx, row.ID, parseUUID(testUserID), pgtype.UUID{},
					service.WakeupInput{Kind: "at", AfterSeconds: 600, AgentID: reviewer, Instruction: "Review the PR."})
				if err != nil {
					t.Fatal(err)
				}
				dbfx.Exec(t, "UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id=$1", rule.ID)
				if err := svc.TickWorkspaces(ctx, row.WorkspaceID); err != nil {
					t.Fatal(err)
				}
			case "timeout retry":
				prior := dbfx.Task(t, reviewer, testutil.Cols{
					"issue_id": id, "runtime_id": reviewRuntime, "status": "failed", "failure_reason": "timeout",
					"workflow_step": review, "started_at": time.Now(), "context": fmt.Sprintf(`{"head_sha":%q}`, newHead),
				})
				dbfx.Task(t, reviewer, testutil.Cols{"issue_id": id, "runtime_id": reviewRuntime, "status": "queued", "workflow_step": review, "retry_of_task_id": prior})
			case "completed head then hand-back":
				updateIssueForTest(t, id, map[string]any{"status": "in_progress", "suppress_run": true}).Want(http.StatusOK)
				updateIssueForTest(t, id, map[string]any{"status": review}).Want(http.StatusOK)
			case "member comment on red":
				req := newRequest(http.MethodPost, "/api/issues/"+id+"/comments", map[string]any{"content": "Can you check the test evidence?"})
				testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", id)).Want(http.StatusCreated)
			case "no CI", "protection forbidden", "rules 403 with no build", "checks unavailable", "stale red and checks unavailable":
				if _, err := testHandler.TaskService.EnqueueTaskForWorkflowHandoff(ctx, row, "", service.RunActor{}); err != nil {
					t.Fatal(err)
				}
			case "agent rerun", "human rerun":
				source := dbfx.Task(t, reviewer, testutil.Cols{"issue_id": id, "runtime_id": reviewRuntime, "status": "completed"})
				var actor pgtype.UUID
				if mode == "human rerun" {
					actor = parseUUID(testUserID)
				}
				if _, err := testHandler.TaskService.RerunIssue(ctx, row.ID, parseUUID(source), pgtype.UUID{}, actor, true, nil); err != nil {
					t.Fatal(err)
				}
			default:
				author, authorID := "agent", worker
				message := "Review the PR."
				fields := testutil.Cols{"author_type": author, "author_id": authorID}
				if mode == "human mention" {
					author, authorID = "member", testUserID
				} else if mode == "plain OpsReview mention on red" || mode == "completed head then OpsReview mention" {
					message = "Please do an OpsReview of the staging maintenance plan."
				} else if mode == "follow-up" {
					dbfx.Task(t, reviewer, testutil.Cols{
						"issue_id": id, "runtime_id": reviewRuntime, "status": "completed", "workflow_step": review,
						"started_at": time.Now(), "context": fmt.Sprintf(`{"head_sha":%q}`, newHead),
					})
					fields["parent_id"] = dbfx.Comment(t, id, "Can you replay the timeout?", testutil.Cols{"author_type": "agent", "author_id": reviewer})
					message = "The build agent answered your question. Please continue the review."
				}
				fields["author_type"], fields["author_id"] = author, authorID
				comment := dbfx.Comment(t, id, message+" [@reviewer](mention://agent/"+reviewer+")", fields)
				if _, err := testHandler.TaskService.EnqueueTaskForMention(ctx, row, parseUUID(reviewer), parseUUID(comment), service.OriginNamed); err != nil {
					t.Fatal(err)
				}
			}
			makeDue := func() {
				dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=now() WHERE issue_id=$1 AND agent_id=$2 AND status='queued'", id, reviewer)
			}
			makeDue()
			waitForClaimCI(t, id)
			claimed, _, _, raw := claimAgentInstructionsForTest(t, reviewRuntime)
			switch mode {
			case "human mention", "human rerun", "plain OpsReview mention on red", "member comment on red",
				"completed head then OpsReview mention", "completed head then hand-back", "completed head then reviewer wakeup",
				"no CI", "protection forbidden", "timeout retry", "follow-up":
				deadline := time.Now().Add(5 * time.Second)
				for claimed == "" && time.Now().Before(deadline) {
					time.Sleep(25 * time.Millisecond)
					makeDue()
					claimed, _, _, raw = claimAgentInstructionsForTest(t, reviewRuntime)
				}
				if claimed == "" {
					t.Fatalf("eligible request did not start: %s", raw)
				}
				if mode == "human mention" {
					before := promtest.ToFloat64(obsmetrics.ReviewCI.WithLabelValues("started_red"))
					var generation time.Time
					dbfx.QueryRow(t, "SELECT dispatched_at FROM agent_task_queue WHERE id=$1", claimed).Scan(&generation)
					for range 2 {
						req := startClaimRequest(claimed, reviewRuntime, generation)
						testutil.Call(t, testHandler.StartTask, req).Want(http.StatusOK)
					}
					if got := promtest.ToFloat64(obsmetrics.ReviewCI.WithLabelValues("started_red")); got != before+1 {
						t.Fatalf("started_red count changed by %v, want 1", got-before)
					}
				}
				if again, _, _, _ := claimAgentInstructionsForTest(t, reviewRuntime); again != "" {
					t.Fatal("one request started two reviews")
				}
				return
			}
			if claimed != "" {
				t.Fatal("automatic trigger dispatched on red CI")
			}
			state.Store(clean)
			refresh(newHead)
			waitForClaimCI(t, id)
			// A refresh can change the PR after claim and before StartTask.
			// Replay the daemon's retry in that case.
			deadline := time.Now().Add(5 * time.Second)
			started := false
			for time.Now().Before(deadline) {
				makeDue()
				claimed, _, _, raw = claimAgentInstructionsForTest(t, reviewRuntime)
				if claimed != "" {
					start := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+claimed+"/start", nil), "taskId", claimed)
					reply := testutil.Call(t, testHandler.StartTask, start)
					if reply.Code == http.StatusOK {
						started = true
						break
					}
					reply.Want(http.StatusConflict)
					raw = reply.Body.String()
				}
				time.Sleep(25 * time.Millisecond)
			}
			if !started {
				t.Fatalf("green head did not start review: %s", raw)
			}
			var admitted int
			dbfx.QueryRow(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND context->>'review_ci_admitted'=$3", id, reviewer, newHead).Scan(&admitted)
			if admitted != 1 {
				t.Fatalf("got %d admitted reviews, want one", admitted)
			}
			if done := completeTaskViaHandler(t, claimed, "Reviewed."); done.Code != http.StatusOK {
				t.Fatalf("complete review: HTTP %d %s", done.Code, done.Body)
			}
			if _, err := testHandler.TaskService.RerunIssue(ctx, row.ID, parseUUID(claimed), pgtype.UUID{}, pgtype.UUID{}, true, nil); err != nil {
				t.Fatal(err)
			}
			if duplicate, _, _, _ := claimAgentInstructionsForTest(t, reviewRuntime); duplicate != "" {
				t.Fatal("agent rerun started a second automatic review on the same head")
			}
		})
	}

}

type recordingTaskWakeup struct {
	mu       sync.Mutex
	runtimes map[string]bool
}

func (r *recordingTaskWakeup) NotifyTaskAvailable(runtimeID, taskID string) {
	// Requeue sends a task-specific hint. The finished lookup sends a
	// runtime-only hint after it makes the delayed task due.
	if taskID != "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runtimes == nil {
		r.runtimes = map[string]bool{}
	}
	r.runtimes[runtimeID] = true
}

func (r *recordingTaskWakeup) woke(runtimeID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runtimes[runtimeID]
}
