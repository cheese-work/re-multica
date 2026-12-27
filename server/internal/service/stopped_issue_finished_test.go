package service

import (
	"context"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"sync"
	"testing"
)

func TestFinishedIssueRecovery(t *testing.T) {
	for _, mode := range []string{"stranded", "disabled", "question", "child", "wakeup", "running", "done", "concurrent", "complete", "blocker", "legacy recovery", "rollback", "older run finishes last", "in_review", "blocked", "cheese_decision"} {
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
			case "in_review", "blocked", "cheese_decision":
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
			if mode == "stranded" || mode == "running" || mode == "complete" || mode == "concurrent" || mode == "rollback" {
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
