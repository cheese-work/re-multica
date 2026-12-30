package service

import (
	"context"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestFinishedIssueRecovery(t *testing.T) {
	for _, mode := range []string{"stranded", "todo", "disabled", "question", "child", "wakeup", "running", "done", "concurrent", "complete", "blocker", "legacy recovery", "rollback", "older run finishes last", "in_review", "blocked", "cheese_decision"} {
		t.Run(mode, func(t *testing.T) {
			f, s, issue, agent := wakeFixture(t)
			ctx := context.Background()
			f.Exec(t, "UPDATE workspace SET settings=settings || jsonb_build_object('stopped_issue_check', $2::boolean) WHERE id=$1", f.WorkspaceID, mode != "disabled")
			f.Exec(t, "UPDATE issue SET status='in_progress', assignee_type='agent', assignee_id=$2 WHERE id=$1", issue, agent)
			current, err := s.Tasks.Queries.GetIssue(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			task, err := s.Tasks.EnqueueTaskForIssue(ctx, current)
			if err != nil {
				t.Fatal(err)
			}
			f.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1", task.ID)
			task, _ = s.Tasks.Queries.GetAgentTask(ctx, task.ID)
			switch mode {
			case "blocker":
				blocker := f.Issue(t, "dependency")
				if err := AddIssueBlocker(ctx, f.q, parseTestUUID(t, f.WorkspaceID), issue, parseTestUUID(t, blocker), "member", parseTestUUID(t, f.UserID)); err != nil {
					t.Fatal(err)
				}
				f.Cleanup(t, "DELETE FROM issue_blocker WHERE issue_id=$1", issue)
			case "legacy recovery":
				f.Exec(t, "UPDATE agent_task_queue SET handoff_note=$2 WHERE id=$1", task.ID, stoppedIssueNote)
			case "older run finishes last":
				other, err := s.Tasks.EnqueueTaskForIssue(ctx, current)
				if err != nil {
					t.Fatal(err)
				}
				f.Exec(t, "UPDATE agent_task_queue SET status='completed',completed_at=now() WHERE id=$1", other.ID)
				f.Exec(t, "UPDATE agent_task_queue SET completed_at=now()+interval '1 second' WHERE id=$1", task.ID)
			case "question":
				c := f.Comment(t, util.UUIDToString(issue), "choose")
				f.Exec(t, "UPDATE comment SET question='{}'::jsonb WHERE id=$1", c)
			case "child":
				f.Issue(t, "open child", testutil.Cols{"parent_issue_id": util.UUIDToString(issue)})
			case "wakeup":
				wakeCreate(t, f, s, task.IssueID, WakeupInput{AgentID: agent, Kind: "event", EventTypes: []string{"comment.created"}, Instruction: "wait"})
			case "running":
				_, err = s.Tasks.EnqueueTaskForIssue(ctx, current)
				if err != nil {
					t.Fatal(err)
				}
			case "todo", "in_review", "blocked", "cheese_decision":
				f.Exec(t, "UPDATE issue SET status=$2 WHERE id=$1", issue, mode)
			case "done":
				f.Exec(t, "UPDATE issue SET status='done' WHERE id=$1", issue)
			}
			if mode == "rollback" {
				ddl := func(sql string) {
					t.Helper()
					if err := testutil.ExecDDL(ctx, f.Pool, sql); err != nil {
						t.Fatal(err)
					}
				}
				ddl("CREATE FUNCTION rc357_fail_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'receipt failure'; END $$")
				ddl("CREATE TRIGGER rc357_fail_receipt BEFORE UPDATE OF context ON agent_task_queue FOR EACH ROW WHEN (NEW.issue_id='" + util.UUIDToString(issue) + "'::uuid AND NEW.context ? 'stopped_issue_recovered') EXECUTE FUNCTION rc357_fail_receipt()")
				err := s.RecoverFinishedIssue(ctx, task)
				ddl("DROP TRIGGER rc357_fail_receipt ON agent_task_queue")
				ddl("DROP FUNCTION rc357_fail_receipt()")
				if err == nil {
					t.Fatal("expected failed receipt")
				}
				if n := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", issue); n != 1 {
					t.Fatalf("partial recovery committed: %d", n)
				}
			}
			if mode == "complete" {
				f.Exec(t, "UPDATE agent_task_queue SET status='running' WHERE id=$1", task.ID)
				if _, err := s.Tasks.CompleteTask(ctx, task.ID, []byte("{}"), "", "", "", false, "", ""); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "concurrent" {
				var wg sync.WaitGroup
				errs := make(chan error, 2)
				for range 2 {
					wg.Go(func() { errs <- s.RecoverFinishedIssue(ctx, task) })
				}
				wg.Wait()
				close(errs)
				for err := range errs {
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			for range 2 {
				if err := s.RecoverFinishedIssue(ctx, task); err != nil {
					t.Fatal(err)
				}
			}
			want := 1
			if mode == "stranded" || mode == "todo" || mode == "running" || mode == "complete" || mode == "concurrent" || mode == "rollback" {
				want = 2
			}
			if mode == "older run finishes last" {
				want = 3
			}
			if got := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", issue); got != want {
				t.Fatalf("runs=%d, want %d", got, want)
			}
			if mode == "stranded" {
				var id string
				f.QueryRow(t, "SELECT id::text FROM agent_task_queue WHERE issue_id=$1 AND id<>$2", issue, task.ID).Scan(&id)
				f.Exec(t, "UPDATE agent_task_queue SET status='completed',completed_at=now() WHERE id=$1", id)
				recovery, err := s.Tasks.Queries.GetAgentTask(ctx, parseTestUUID(t, id))
				if err != nil {
					t.Fatal(err)
				}
				if err := s.RecoverFinishedIssue(ctx, recovery); err != nil {
					t.Fatal(err)
				}
				if got := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", issue); got != 2 {
					t.Fatalf("recovery loop: %d", got)
				}
			}
		})
	}
}

func TestFinishedIssueRecoveryAfterTodoComment(t *testing.T) {
	for _, tc := range []struct {
		name         string
		priorComment bool
		priorWork    bool
		deleted      bool
		wantRecovery int
	}{
		{name: "first comment"},
		{name: "another comment", priorComment: true},
		{name: "deleted trigger comment", deleted: true},
		{name: "work already ran", priorWork: true, wantRecovery: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s, issue, agent := wakeFixture(t)
			ctx := t.Context()
			f.Exec(t, "UPDATE workspace SET settings=settings || jsonb_build_object('stopped_issue_check',true) WHERE id=$1", f.WorkspaceID)
			f.Exec(t, "UPDATE issue SET status='todo', assignee_type='agent', assignee_id=$2 WHERE id=$1", issue, agent)
			current, err := s.Tasks.Queries.GetIssue(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			enqueueComment := func() db.AgentTaskQueue {
				t.Helper()
				comment := f.Comment(t, util.UUIDToString(issue), "Could you answer a question?")
				task, err := s.Tasks.EnqueueTaskForMention(ctx, current, current.AssigneeID, parseTestUUID(t, comment), OriginNamed)
				if err != nil {
					t.Fatal(err)
				}
				return task
			}
			if tc.priorComment {
				prior := enqueueComment()
				f.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1", prior.ID)
			}
			if tc.priorWork {
				prior, err := s.Tasks.EnqueueTaskForIssue(ctx, current)
				if err != nil {
					t.Fatal(err)
				}
				f.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1", prior.ID)
			}
			task := enqueueComment()
			if tc.deleted {
				f.Exec(t, "UPDATE agent_task_queue SET trigger_comment_id=NULL WHERE id=$1", task.ID)
			}
			f.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1", task.ID)
			task, err = s.Tasks.Queries.GetAgentTask(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.RecoverFinishedIssue(ctx, task); err != nil {
				t.Fatal(err)
			}
			if got := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND status='queued'", issue); got != tc.wantRecovery {
				t.Fatalf("queued recovery runs=%d, want %d", got, tc.wantRecovery)
			}
		})
	}
}

func TestFinishedIssueRecoveryAfterFailure(t *testing.T) {
	for _, tc := range []struct {
		name, status, reason, diagnostic, wantQueuedReason string
		sweep                                              bool
		attempt                                            int32
	}{
		{"polling timeout", "in_progress", "polling_timeout", "polling_timeout: a tool was still polling", "recovery", false, 1},
		{"before agent launch", "todo", "agent_error.process_failure", "rc-run: not starting the run: exit 125", "recovery", false, 1},
		{"sweep", "in_progress", "agent_error.process_failure", "run interrupted", "recovery", true, 1},
		{"retry already created", "in_progress", "timeout", "runtime timeout", "retry", false, 1},
		{"terminal retry on todo", "todo", "timeout", "runtime timeout", "recovery", false, 2},
		{"blocked after exhausted retries", "in_progress", "timeout", "runtime timeout", "", false, 2},
		{"provider policy refusal", "in_progress", taskfailure.ReasonAgentProviderContentFilter.String(), "provider refused the request", "", false, 1},
		{"unconfirmed cleanup", "in_progress", taskfailure.ReasonProcessCleanupUnconfirmed.String(), "process cleanup unconfirmed", "", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, svc, issue, agent := wakeFixture(t)
			ctx := t.Context()
			f.Exec(t, "UPDATE workspace SET settings=settings || jsonb_build_object('stopped_issue_check',true) WHERE id=$1", f.WorkspaceID)
			f.Exec(t, "UPDATE issue SET status=$2, assignee_type='agent', assignee_id=$3 WHERE id=$1", issue, tc.status, agent)
			current, err := svc.Tasks.Queries.GetIssue(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			task, err := svc.Tasks.EnqueueTaskForIssue(ctx, current)
			if err != nil {
				t.Fatal(err)
			}
			f.Exec(t, "UPDATE agent_task_queue SET status='running', started_at=now(), attempt=$2, max_attempts=2 WHERE id=$1", task.ID, tc.attempt)

			fail := func() {
				t.Helper()
				if tc.sweep {
					f.Exec(t, "UPDATE agent_task_queue SET status='failed', completed_at=now(), failure_reason=$2, error=$3 WHERE id=$1", task.ID, tc.reason, tc.diagnostic)
					failed, err := svc.Tasks.Queries.GetAgentTask(ctx, task.ID)
					if err != nil {
						t.Fatal(err)
					}
					svc.Tasks.HandleFailedTasks(ctx, []db.AgentTaskQueue{failed})
					return
				}
				if _, err := svc.Tasks.FailTask(ctx, task.ID, tc.diagnostic, "", "", "", tc.reason, false, "", ""); err != nil {
					t.Fatal(err)
				}
			}
			fail()

			wantRuns := 1
			if tc.wantQueuedReason != "" {
				wantRuns = 2
			}
			if got := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", issue); got != wantRuns {
				t.Fatalf("runs=%d, want %d", got, wantRuns)
			}
			if tc.wantQueuedReason == "" {
				return
			}
			var id, queuedReason string
			f.QueryRow(t, `SELECT id::text, CASE WHEN context ? 'stopped_issue_recovery' THEN 'recovery'
				WHEN retry_of_task_id=$2 THEN 'retry' ELSE 'other' END FROM agent_task_queue
				WHERE issue_id=$1 AND id<>$2 AND status='queued'`, issue, task.ID).Scan(&id, &queuedReason)
			if queuedReason != tc.wantQueuedReason {
				t.Fatalf("queued run reason=%q, want %q", queuedReason, tc.wantQueuedReason)
			}
			if queuedReason == "recovery" {
				f.Exec(t, "UPDATE agent_task_queue SET status='running', started_at=now() WHERE id=$1", id)
				if _, err := svc.Tasks.FailTask(ctx, parseTestUUID(t, id), "run failed again", "", "", "", "agent_error.process_failure", false, "", ""); err != nil {
					t.Fatal(err)
				}
				if got := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", issue); got != 2 {
					t.Fatalf("recovery loop: %d runs", got)
				}
			}
		})
	}
}
