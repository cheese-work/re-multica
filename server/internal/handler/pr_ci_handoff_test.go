package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	const bot = "multica-test[bot]"
	const authorBranch = "agent/rc-1469"
	commitAt := time.Now().Add(-30 * time.Second).UTC()
	authorRun := testutil.Cols{
		"runtime_id": runtime, "status": "completed", "workflow_step": "in_progress",
		"started_at": commitAt.Add(-time.Minute), "completed_at": commitAt.Add(time.Second),
	}
	const head = "5afe0000000000000000000000000000000000a1"
	const newHead = "5afe0000000000000000000000000000000000a2"
	pr, err := testHandler.Queries.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: inst, RepoOwner: "acme", RepoName: "ci-handoff",
		PrNumber: 1, Title: "Fix", State: "draft", HeadSha: head,
		Branch: pgtype.Text{String: authorBranch, Valid: true}, AuthorLogin: pgtype.Text{String: bot, Valid: true},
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
	var authorLookup atomic.Pointer[struct {
		started chan struct{}
		release chan struct{}
		once    sync.Once
	}]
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
		current := state.Load().(githubState)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", inst):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"ghs_test","permissions":{"pull_requests":"read","checks":"read","statuses":"read","issues":"read"}}`)
		case r.URL.Path == "/repos/acme/ci-handoff/pulls/1" || r.URL.Path == "/repos/acme/ci-handoff/pulls/2":
			fmt.Fprintf(w, `{"head":{"sha":%q},"base":{"ref":"main"},"body":%q,"mergeable":%t,"mergeable_state":"draft","state":"open","draft":true,"merged":false,"labels":%s,"updated_at":%q}`, current.head, current.body, current.mergeable, current.labels, current.updated)
		case strings.HasSuffix(r.URL.Path, "/commits/"+current.head):
			if lookup := authorLookup.Load(); lookup != nil {
				lookup.once.Do(func() { close(lookup.started) })
				select {
				case <-lookup.release:
					http.Error(w, "commit unavailable", http.StatusBadGateway)
				case <-r.Context().Done():
				}
				return
			}
			fmt.Fprintf(w, `{"sha":%q,"author":{"login":%q,"type":"Bot"},"commit":{"author":{"name":"worker (Multica)","date":%q}}}`,
				current.head, bot, commitAt.Format(time.RFC3339))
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
	waitForClaimCI := func(t *testing.T, issueID string) reviewClaimResult {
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
			if result, pending := testHandler.lookupClaimReviewCI(parseUUID(issueID), prs[0]); !pending {
				return result
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("claim CI lookup did not finish")
		return reviewClaimResult{}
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
			dbfx.Exec(t, "UPDATE github_pull_request SET branch=$2 WHERE id=$1", pr.ID, authorBranch)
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
	t.Run("red handback respects shared Stop history", func(t *testing.T) {
		t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
		id := dbfx.Issue(t, "Red review Stop", testutil.Cols{
			"project_id": project, "status": review, "assignee_type": "agent", "assignee_id": reviewer,
		})
		// Keep the transaction assertions off the PR used by the webhook
		// fixture, which can have a trailing refresh after its callback.
		stopPR, err := testHandler.Queries.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{
			WorkspaceID: pr.WorkspaceID, InstallationID: inst, RepoOwner: pr.RepoOwner, RepoName: pr.RepoName,
			PrNumber: 2, Title: "Stop fixture", State: "draft", HeadSha: newHead, Branch: pr.Branch, AuthorLogin: pr.AuthorLogin,
			PrCreatedAt: pr.PrCreatedAt, PrUpdatedAt: pr.PrUpdatedAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		dbfx.Cleanup(t, "DELETE FROM github_pull_request WHERE id=$1", stopPR.ID)
		dbfx.Exec(t, `UPDATE github_pull_request SET snapshot_head_sha=head_sha,
			snapshot_fetched_at=now(), api_mergeable='MERGEABLE', checks_rollup_state='FAILURE' WHERE id=$1`, stopPR.ID)
		dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), id)
		dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE issue_id=$1", id)
		dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id,pull_request_id) VALUES ($1,$2)", id, stopPR.ID)
		dbfx.Task(t, worker, authorRun, testutil.Cols{"issue_id": id})
		other := dbfx.Agent(t, "another agent on the PR branch", runtime)
		dbfx.Task(t, other, testutil.Cols{"issue_id": id, "runtime_id": runtime, "status": "completed",
			"workflow_step": "in_progress", "started_at": commitAt, "completed_at": time.Now(), "branch_name": authorBranch})
		row, err := testHandler.Queries.GetIssue(ctx, parseUUID(id))
		if err != nil {
			t.Fatal(err)
		}
		prs, err := testHandler.Queries.ListPullRequestsByIssue(ctx, row.ID)
		if err != nil || len(prs) != 1 {
			t.Fatalf("linked PR: %v, %v", prs, err)
		}
		result := waitForClaimCI(t, id)
		if result.author != parseUUID(worker) {
			t.Fatalf("shared branch resolved author %s, want %s", uuidToString(result.author), worker)
		}
		reviewTask := db.AgentTaskQueue{AgentID: parseUUID(reviewer), OriginatorUserID: parseUUID(testUserID)}
		stale := prs[0]
		stale.SnapshotFetchedAt.Time = stale.SnapshotFetchedAt.Time.Add(-time.Second)
		if sent, err := testHandler.returnRedReviewToAuthor(t.Context(), row, stale, reviewTask, result.author); sent || err != nil {
			t.Fatalf("changed snapshot must skip hand-back: sent=%t, err=%v", sent, err)
		}
		note := reviewCITimeoutNote(prs[0].PrNumber, prs[0].HeadSha)
		dbfx.ExerciseRecoveryStops(t, id, worker, runtime, nil, func(t *testing.T, allow bool) {
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id=$1 AND handoff_note=$2"), id, note)
			for range 2 {
				sent, err := testHandler.returnRedReviewToAuthor(t.Context(), row, prs[0], reviewTask, result.author)
				if (allow && (!sent || err != nil)) || (!allow && (sent || !errors.Is(err, errRecoveryStopped))) {
					t.Fatalf("red handback sent=%t, err=%v, want allowed=%t", sent, err, allow)
				}
			}
			var authored, total int
			dbfx.QueryRow(t, `SELECT count(*) FILTER (WHERE agent_id=$3), count(*) FROM agent_task_queue
				WHERE issue_id=$1 AND handoff_note=$2`, id, note, worker).Scan(&authored, &total)
			want := 0
			if allow {
				want = 1
			}
			if authored != want || total != want {
				t.Fatalf("red handbacks: author=%d total=%d, want %d for the author", authored, total, want)
			}
		})
	})
	t.Run("manual transition waits", func(t *testing.T) {
		// Keep a failed assertion here from leaving a review ahead of the
		// independent batch and trigger cases on the same runtime.
		dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id=$1 AND agent_id=$2"), issue, reviewer)
		claim := func() (string, string) {
			t.Helper()
			waitForClaimCI(t, issue)
			dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=now() WHERE issue_id=$1 AND agent_id=$2 AND status='queued'", issue, reviewer)
			task, _, _, raw := claimAgentInstructionsForTest(t, reviewRuntime)
			return task, raw
		}
		claimGreen := func(want string) string {
			t.Helper()
			deadline := time.Now().Add(5 * time.Second)
			for {
				task, raw := claim()
				if task != "" && (want == "" || task == want) {
					return task
				}
				if task != "" || time.Now().After(deadline) {
					t.Fatalf("green head did not release expected review %q: %s", want, raw)
				}
			}
		}
		red := clean
		red.conclusion = "failure"
		state.Store(red)
		refresh(newHead)
		updateIssueForTest(t, issue, map[string]any{"status": review}).Want(http.StatusOK)
		dbfx.Task(t, worker, authorRun, testutil.Cols{"issue_id": issue})
		if terminal == "fresh" {
			t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
		} else {
			dbfx.Exec(t, "UPDATE agent_task_queue SET created_at=now()-interval '31 minutes' WHERE issue_id=$1 AND agent_id=$2 AND status='queued'", issue, reviewer)
		}
		before := promtest.ToFloat64(obsmetrics.ReviewCI.WithLabelValues("delayed"))
		deadline := time.Now().Add(5 * time.Second)
		for {
			if task, _ := claim(); task != "" {
				t.Fatal("manual transition dispatched a reviewer on red CI")
			}
			var authorNotified bool
			dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND handoff_note LIKE 'Review is waiting%')", issue, worker).Scan(&authorNotified)
			if authorNotified {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the author agent did not get the CI hand-back")
			}
		}
		if got := promtest.ToFloat64(obsmetrics.ReviewCI.WithLabelValues("delayed")); got != before+1 {
			t.Fatalf("delayed count changed by %v, want 1", got-before)
		}
		var loggedHead string
		dbfx.QueryRow(t, "SELECT COALESCE(context->>'review_ci_logged_red_head','') FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND status='queued'", issue, reviewer).Scan(&loggedHead)
		if loggedHead != newHead {
			t.Fatalf("red CI diagnostic recorded head %q, want %q", loggedHead, newHead)
		}
		state.Store(clean)
		refresh(newHead)
		task := claimGreen("")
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
		claimGreen(task)
		expireGrant := func(id string) {
			dbfx.Exec(t, "UPDATE agent_task_queue SET context=context || '{\"review_ci_valid_until\":1}' WHERE id=$1", id)
		}
		state.Store(red) // no refresh: only a live check at start can see it
		expireGrant(task)
		other := dbfx.Agent(t, "recent worker", runtime)
		dbfx.Task(t, other, testutil.Cols{"issue_id": issue, "runtime_id": runtime, "status": "completed",
			"workflow_step": "in_progress", "started_at": time.Now(), "completed_at": time.Now()})
		dbfx.Exec(t, `UPDATE agent_task_queue SET created_at=now()-interval '31 minutes',
			context=context || '{"review_ci_timeout_notified":false}' WHERE id=$1`, task)
		startReview(task, http.StatusConflict)
		var wrongRecipient bool
		dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND handoff_note=$3)",
			issue, other, reviewCITimeoutNote(pr.PrNumber, newHead)).Scan(&wrongRecipient)
		if wrongRecipient {
			t.Fatal("expired start grant sent the red CI hand-back to an agent before resolving the author")
		}
		state.Store(clean)
		claimGreen(task)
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
		t.Run("slow author lookup leaves the next batch claim runnable", func(t *testing.T) {
			t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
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
			current.head, current.conclusion = newHead, "failure"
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
			lookup := struct {
				started chan struct{}
				release chan struct{}
				once    sync.Once
			}{started: make(chan struct{}), release: make(chan struct{})}
			var release sync.Once
			finishLookup := func() { release.Do(func() { close(lookup.release) }) }
			authorLookup.Store(&lookup)
			defer authorLookup.Store(nil)
			defer finishLookup()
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
			select {
			case <-lookup.started:
			case <-time.After(5 * time.Second):
				t.Fatal("the asynchronous claim lookup did not start author attribution")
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
			finishLookup()
			deadline := time.Now().Add(16 * time.Second)
			for {
				var due bool
				dbfx.QueryRow(t, "SELECT not_before<=now() FROM agent_task_queue WHERE id=$1", first).Scan(&due)
				if due && wakeups.woke(reviewRuntime) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("finished CI lookup did not wake the review runtime")
				}
				time.Sleep(25 * time.Millisecond)
			}
			h.reviewClaimLookups.mu.Lock()
			result := h.reviewClaimLookups.results[reviewClaimLookupKey{issueID: parseUUID(reviewIssue), prID: pr.ID, head: newHead}]
			h.reviewClaimLookups.mu.Unlock()
			if !result.requiredCIFailed || result.err != nil || result.author.Valid {
				t.Fatalf("failed author lookup must preserve red CI without suggesting a recipient: %+v", result)
			}
			state.Store(clean)
			refresh(newHead)
			dbfx.Exec(t, "UPDATE github_pull_request SET updated_at=clock_timestamp() WHERE id=$1", pr.ID)
			dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=now() WHERE id=$1", first)
			for time.Now().Before(deadline) {
				if got := poll(); len(got) == 1 && got[0].ID == first {
					h.reviewClaimLookups.mu.Lock()
					green := h.reviewClaimLookups.results[reviewClaimLookupKey{issueID: parseUUID(reviewIssue), prID: pr.ID, head: newHead}]
					h.reviewClaimLookups.mu.Unlock()
					if !green.ready || time.Until(green.expiresAt) <= 3*time.Minute {
						t.Errorf("green result ready=%t expires in %s, want more than the 3m poll", green.ready, time.Until(green.expiresAt))
					}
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
			t.Fatal("review never started after CI became green")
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
