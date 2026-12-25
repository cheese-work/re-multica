package handler

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type quietFixture struct {
	runtimeID, issueID, root string
	issue                    db.Issue
	agent                    db.Agent
	t                        *testing.T
}

func newQuietFixture(t *testing.T, window time.Duration, priority string) *quietFixture {
	t.Helper()
	if testHandler == nil {
		t.Skip("database not available")
	}
	previous := testHandler.TaskService.CommentQuietWindow
	testHandler.TaskService.CommentQuietWindow = window
	t.Cleanup(func() { testHandler.TaskService.CommentQuietWindow = previous })

	f := &quietFixture{t: t, runtimeID: dbfx.Runtime(t, "quiet window runtime")}
	agentID := dbfx.Agent(t, "quiet window agent", f.runtimeID)
	f.issueID = dbfx.Issue(t, "quiet window issue", testutil.Cols{"assignee_type": "agent", "assignee_id": agentID, "priority": priority})
	f.root = dbfx.Comment(t, f.issueID, "first")
	t.Cleanup(func() { dbfx.Exec(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID) })
	var err error
	if f.issue, err = testHandler.Queries.GetIssue(context.Background(), parseUUID(f.issueID)); err != nil {
		t.Fatal(err)
	}
	if f.agent, err = testHandler.Queries.GetAgent(context.Background(), parseUUID(agentID)); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *quietFixture) comment(commentID string, pending bool, want DispatchStatus) {
	f.t.Helper()
	result := testHandler.enqueueCommentAgentTriggers(context.Background(), f.issue, commentDeliverySourceForTest(f.t, parseUUID(commentID)),
		[]commentAgentTrigger{{Agent: f.agent, Source: commentTriggerSourceIssueAssignee, AlreadyPending: pending}})
	if got := result[uuidToString(f.agent.ID)].status; got != want {
		f.t.Fatalf("enqueue: got %s, want %s", got, want)
	}
}

func (f *quietFixture) reply(body string) string {
	return dbfx.Comment(f.t, f.issueID, body, testutil.Cols{"parent_id": f.root})
}

func (f *quietFixture) claim() *db.AgentTaskQueue {
	f.t.Helper()
	task, err := testHandler.TaskService.ClaimTask(context.Background(), f.agent.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return task
}

func (f *quietFixture) tasks() []db.AgentTaskQueue {
	f.t.Helper()
	tasks, err := testHandler.Queries.ListTasksByIssue(context.Background(), parseUUID(f.issueID))
	if err != nil {
		f.t.Fatal(err)
	}
	return tasks
}

func (f *quietFixture) elapse() {
	dbfx.Exec(f.t, `UPDATE agent_task_queue SET not_before = now() - interval '1 second' WHERE issue_id = $1`, f.issueID)
}

func TestCommentBurstWaitsForQuietWindowAndRunsOnce(t *testing.T) {
	f := newQuietFixture(t, 10*time.Second, "medium")
	f.comment(f.root, false, DispatchQueued)
	if got := f.claim(); got != nil {
		t.Fatal("first comment of a burst was claimed inside the quiet window")
	}
	// A follow-up restarts the window.
	f.elapse()
	second := f.reply("second")
	f.comment(second, true, DispatchCoalesced)
	if got := f.claim(); got != nil {
		t.Fatal("follow-up did not restart the quiet window")
	}
	f.elapse()
	claimed := f.claim()
	if claimed == nil || uuidToString(claimed.TriggerCommentID) != second || len(claimed.CoalescedCommentIds) != 1 {
		t.Fatalf("burst did not become one run: %+v", claimed)
	}
	if n := len(f.tasks()); n != 1 {
		t.Fatalf("got %d runs, want 1", n)
	}
}

func TestQuietWindowStopsAtOneMinute(t *testing.T) {
	f := newQuietFixture(t, 10*time.Second, "medium")
	f.comment(f.root, false, DispatchQueued)
	dbfx.Exec(t, `UPDATE agent_task_queue SET created_at = now() - interval '61 seconds' WHERE issue_id = $1`, f.issueID)
	f.comment(f.reply("still typing"), true, DispatchCoalesced)
	if f.claim() == nil {
		t.Fatal("a run older than the maximum wait must be claimable")
	}
}

func TestUrgentCommentIsClaimedAtOnce(t *testing.T) {
	f := newQuietFixture(t, 10*time.Second, "urgent")
	f.comment(f.root, false, DispatchQueued)
	if f.claim() == nil {
		t.Fatal("urgent comment run was held back")
	}
}

func TestUrgentFollowUpFlushesWaitingRun(t *testing.T) {
	f := newQuietFixture(t, 10*time.Second, "medium")
	f.comment(f.root, false, DispatchQueued)
	f.issue.Priority = "urgent"
	f.comment(f.reply("now please"), true, DispatchCoalesced)
	if f.claim() == nil {
		t.Fatal("urgent follow-up did not flush the waiting run")
	}
}

func TestQuietWindowOffClaimsAtOnce(t *testing.T) {
	f := newQuietFixture(t, 0, "medium")
	f.comment(f.root, false, DispatchQueued)
	if f.claim() == nil {
		t.Fatal("run held back with the window off")
	}
}

type quietWakeups chan string

func (q quietWakeups) NotifyTaskAvailable(_, taskID string) { q <- taskID }

func TestQuietWindowWakesDaemonWhenItEnds(t *testing.T) {
	const window = 300 * time.Millisecond
	f := newQuietFixture(t, window, "medium")
	wakeups := make(quietWakeups, 8)
	previous := testHandler.TaskService.Wakeup
	testHandler.TaskService.Wakeup = wakeups
	t.Cleanup(func() { testHandler.TaskService.Wakeup = previous })

	start := time.Now()
	f.comment(f.root, false, DispatchQueued)
	for {
		select {
		case <-wakeups:
			if time.Since(start) < window {
				continue
			}
			if f.claim() == nil {
				t.Fatal("woken daemon found nothing to claim")
			}
			return
		case <-time.After(5 * time.Second):
			t.Fatal("no wakeup after the quiet window")
		}
	}
}

// Row-lock interleaving (MUL-9501): a comment merge holds the queued row while a
// daemon claims. The claim must skip the row without blocking or deadlocking,
// and must see the restarted window once the merge commits.
func TestClaimInterleavedWithQuietWindowMerge(t *testing.T) {
	f := newQuietFixture(t, 10*time.Second, "medium")
	f.comment(f.root, false, DispatchQueued)
	f.elapse()
	second := f.reply("second")

	ctx := t.Context()
	tx, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := db.New(tx).MergeCommentIntoPendingTask(ctx, db.MergeCommentIntoPendingTaskParams{
		IssueID: f.issue.ID, AgentID: f.agent.ID, NewTriggerCommentID: parseUUID(second),
		QuietSecs:           pgtype.Float8{Float64: 10, Valid: true},
		MaxQuietSecs:        60,
		NewOriginatorUserID: parseUUID(testUserID), NewAccountableUserID: parseUUID(testUserID),
		NewOriginatorSource: pgtype.Text{String: "direct_human", Valid: true},
	}); err != nil {
		t.Fatalf("merge: %v", err)
	}

	claim := func() <-chan *db.AgentTaskQueue {
		done := make(chan *db.AgentTaskQueue, 1)
		go func() {
			task, err := testHandler.TaskService.ClaimTask(context.Background(), f.agent.ID)
			if err != nil {
				t.Errorf("claim: %v", err)
			}
			done <- task
		}()
		return done
	}
	select {
	case task := <-claim():
		if task != nil {
			t.Fatal("claimed a run while a merge held it")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("claim blocked behind the merge")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if task := <-claim(); task != nil {
		t.Fatal("claim ignored the window restarted by the merge")
	}
}
