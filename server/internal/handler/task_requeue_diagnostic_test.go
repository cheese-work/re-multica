package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestProcessCleanupRequeueDiagnostic(t *testing.T) {
	t.Setenv("MULTICA_FLOW_RECOVERY", "")
	runtime := dbfx.Runtime(t, "RC-661 runtime")
	agent := dbfx.Agent(t, "RC-661 worker", runtime)
	issue := dbfx.Issue(t, "RC-661 review requeued during process cleanup")
	id := parseUUID(dbfx.Task(t, agent, testutil.Cols{"runtime_id": runtime, "issue_id": issue, "status": "queued", "created_at": time.Now().Add(-6 * time.Hour)}))
	noticeKey := uuidToString(id) + "/process cleanup"
	dbfx.Cleanup(t, "DELETE FROM inbox_item WHERE workspace_id=$1 AND details->>'claim_requeue'=$2", testWorkspaceID, noticeKey)
	var newer string
	for attempt := 1; attempt <= 130; attempt++ {
		if attempt == 11 {
			t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
		}
		dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched', dispatched_at=clock_timestamp() WHERE id=$1", id)
		task, err := testHandler.Queries.GetAgentTask(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		requeued, err := testHandler.TaskService.RequeueTaskForProcessCleanup(t.Context(), task)
		if err != nil {
			t.Fatal(err)
		}
		var diagnostic struct {
			Counts map[string]int `json:"claim_requeue_counts"`
		}
		if err := json.Unmarshal(requeued.Context, &diagnostic); err != nil {
			t.Fatal(err)
		}
		if got, want := diagnostic.Counts["process cleanup"], min(attempt, 12); got != want {
			t.Fatalf("requeue %d: stored count = %d, want %d", attempt, got, want)
		}
		if _, err := testHandler.TaskService.RequeueTaskForProcessCleanup(t.Context(), task); err == nil {
			t.Fatal("duplicate delivery of an old claim requeued the task")
		}
		if attempt == 12 {
			newer = dbfx.Task(t, agent, testutil.Cols{"runtime_id": runtime, "issue_id": issue, "status": "running", "started_at": time.Now()})
		}
		if attempt == 13 {
			dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=clock_timestamp() WHERE id=$1", newer)
		}
		var count int
		dbfx.QueryRow(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND NOT archived AND details->>'claim_requeue'=$3",
			testWorkspaceID, testUserID, noticeKey).Scan(&count)
		want := 0
		if attempt >= 11 {
			want = 1
		}
		if count != want {
			t.Fatalf("requeue %d: Inbox notices = %d, want %d", attempt, count, want)
		}
	}
	var body string
	dbfx.QueryRow(t, "SELECT body FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND NOT archived AND details->>'claim_requeue'=$3 AND issue_id=$4",
		testWorkspaceID, testUserID, noticeKey, issue).Scan(&body)
	for _, field := range []string{uuidToString(id), "6h", "process cleanup", "runtime operator"} {
		if !strings.Contains(body, field) {
			t.Errorf("notice missing %q: %q", field, body)
		}
	}
}

func TestHealthyReviewCIWaitDoesNotCountAsClaimFailure(t *testing.T) {
	t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
	f := newReviewQueueFixture(t, 1, 0, 0)
	issue, err := testHandler.Queries.GetIssue(t.Context(), parseUUID(f.issueID))
	if err != nil {
		t.Fatal(err)
	}
	prs, err := testHandler.Queries.ListPullRequestsByIssue(t.Context(), issue.ID)
	if err != nil || len(prs) != 1 {
		t.Fatalf("linked PRs = %d, err = %v", len(prs), err)
	}
	pr := prs[0]
	key := reviewClaimLookupKey{issueID: issue.ID, prID: pr.ID, head: pr.HeadSha}
	old := testHandler.reviewClaimLookups
	testHandler.reviewClaimLookups = &reviewClaimLookups{
		results: map[reviewClaimLookupKey]reviewClaimResult{
			key: {prUpdatedAt: pr.UpdatedAt.Time, expiresAt: time.Now().Add(time.Hour)},
		},
	}
	t.Cleanup(func() { testHandler.reviewClaimLookups = old })
	id := parseUUID(f.review)
	dbfx.Cleanup(t, "DELETE FROM inbox_item WHERE issue_id=$1", f.issueID)
	for range 12 {
		dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched', dispatched_at=clock_timestamp() WHERE id=$1", id)
		task, err := testHandler.Queries.GetAgentTask(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if failure := testHandler.checkGitHubReviewClaim(t.Context(), issue, pr, &task, false); failure == nil || failure.outcome != "review_ci_wait" {
			t.Fatalf("claim outcome = %+v, want CI wait", failure)
		}
	}
	var counted, noticed bool
	dbfx.QueryRow(t, `SELECT context ? 'claim_requeue_counts',
		EXISTS (SELECT 1 FROM inbox_item WHERE issue_id=$2 AND details ? 'claim_requeue')
		FROM agent_task_queue WHERE id=$1 AND status='queued'`, id, f.issueID).Scan(&counted, &noticed)
	if counted || noticed {
		t.Fatalf("healthy CI wait was counted=%t, noticed=%t", counted, noticed)
	}
}

func TestReviewCITimeoutHandbackRespectsStop(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	ctx := t.Context()
	issue, err := testHandler.Queries.GetIssue(ctx, parseUUID(f.issueID))
	if err != nil {
		t.Fatal(err)
	}
	pr := db.ListPullRequestsByIssueRow{PrNumber: 123, HeadSha: reviewHeadH}
	review, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(f.review))
	if err != nil {
		t.Fatal(err)
	}
	dbfx.ExerciseRecoveryStops(t, f.issueID, f.authorID, f.codex, nil, func(t *testing.T, allow bool) {
		note := reviewCITimeoutNote(pr.PrNumber, pr.HeadSha)
		dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id=$1 AND handoff_note=$2"), f.issueID, note)
		if got := testHandler.returnReviewCIToAuthor(t.Context(), issue, pr, review); got != allow {
			t.Fatalf("CI timeout hand-back = %t, want %t", got, allow)
		}
	})
}
