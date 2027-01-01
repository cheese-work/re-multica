package handler

import (
	"context"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestCommentDispatchArmsFollowup(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	for _, scenario := range []string{"concurrent delivery", "wakeup storage failure", "expired wakeup"} {
		t.Run(scenario, func(t *testing.T) {
			runtimeID := dbfx.Runtime(t, "dispatch follow-up runtime")
			agentID := dbfx.Agent(t, "dispatch follow-up reviewer", runtimeID)
			issueID := dbfx.Issue(t, "dispatch follow-up", testutil.Cols{
				"status": "in_progress", "assignee_type": "agent", "assignee_id": agentID,
			})
			commentID := dbfx.Comment(t, issueID, "Review the submitted revision and return the exact-head verdict.")
			t.Cleanup(func() {
				_, _ = testPool.Exec(context.Background(), "DELETE FROM issue_wakeup WHERE issue_id=$1", issueID)
				_, _ = testPool.Exec(context.Background(), "DELETE FROM comment_delivery_obligation WHERE issue_id=$1", issueID)
				_, _ = testPool.Exec(context.Background(), testutil.DeleteTasksWhere("issue_id=$1"), issueID)
			})
			issue, err := testHandler.Queries.GetIssue(t.Context(), parseUUID(issueID))
			if err != nil {
				t.Fatal(err)
			}
			agent, err := testHandler.Queries.GetAgent(t.Context(), parseUUID(agentID))
			if err != nil {
				t.Fatal(err)
			}
			source := commentDeliverySourceForTest(t, parseUUID(commentID))
			h := New(db.New(testPool), testPool, testHandler.Hub, events.New(), service.NewEmailService(), nil, nil, analytics.NoopClient{}, Config{DispatchFollowupEnabled: true})
			dispatch := func() DispatchStatus {
				status, _ := h.resolveCommentTriggerEnqueue(t.Context(), issue,
					commentAgentTrigger{Agent: agent, Source: commentTriggerSourceMentionAgent}, source)
				return status
			}
			countTasks := func() int {
				var n int
				dbfx.QueryRow(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND trigger_comment_id=$3", issueID, agentID, commentID).Scan(&n)
				return n
			}
			requireActiveWait := func() {
				t.Helper()
				var n int
				dbfx.QueryRow(t, `SELECT count(*) FROM issue_wakeup
					WHERE issue_id=$1 AND agent_id=$2 AND parent_comment_id=$3
					AND enabled AND next_fire_at > clock_timestamp() AND instruction <> ''`, issueID, agentID, commentID).Scan(&n)
				if n != 1 {
					t.Fatalf("active follow-up waits = %d, want 1", n)
				}
			}

			switch scenario {
			case "concurrent delivery":
				start := make(chan struct{})
				statuses := make(chan DispatchStatus, 2)
				for range 2 {
					go func() {
						<-start
						statuses <- dispatch()
					}()
				}
				close(start)
				first, second := <-statuses, <-statuses
				if first != DispatchQueued && second != DispatchQueued {
					t.Fatalf("dispatch statuses = %s, %s, want a queued delivery", first, second)
				}
			case "wakeup storage failure":
				name := "dispatch_wait_fail_" + strings.ReplaceAll(issueID, "-", "")
				ddl := func(sql string) {
					t.Helper()
					if err := testutil.ExecDDL(t.Context(), testPool, sql); err != nil {
						t.Fatal(err)
					}
				}
				ddl("CREATE FUNCTION " + name + "() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected wakeup write failure'; END $$; " +
					"CREATE TRIGGER " + name + " BEFORE INSERT OR UPDATE ON issue_wakeup FOR EACH ROW WHEN (NEW.issue_id = '" + issueID + "'::uuid) EXECUTE FUNCTION " + name + "()")
				removeFault := "DROP TRIGGER IF EXISTS " + name + " ON issue_wakeup; DROP FUNCTION IF EXISTS " + name + "()"
				t.Cleanup(func() {
					if err := testutil.ExecDDL(context.Background(), testPool, removeFault); err != nil {
						t.Error(err)
					}
				})
				if status, n := dispatch(), countTasks(); status == DispatchQueued || status == DispatchCoalesced || n != 0 {
					t.Fatalf("wakeup write failure returned %s and created %d tasks", status, n)
				}
				ddl(removeFault)
				dbfx.Exec(t, "UPDATE comment_delivery_obligation SET next_attempt_at=now() WHERE comment_id=$1", commentID)
				dispatch()
			case "expired wakeup":
				if status := dispatch(); status != DispatchQueued {
					t.Fatalf("initial delivery = %s, want queued", status)
				}
				requireActiveWait()
				var originalTaskID string
				dbfx.QueryRow(t, "SELECT id::text FROM agent_task_queue WHERE issue_id=$1 AND trigger_comment_id=$2", issueID, commentID).Scan(&originalTaskID)
				dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', dispatched_at=now(), started_at=now(), completed_at=now(),
					delivered_comment_ids=ARRAY[trigger_comment_id] WHERE id=$1`, originalTaskID)
				// Cross the database deadline without turning off the original rule.
				dbfx.Exec(t, "UPDATE issue_wakeup SET next_fire_at=clock_timestamp() WHERE issue_id=$1", issueID)
				dispatch()
				var retained bool
				dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE id=$1 AND trigger_comment_id=$2)", originalTaskID, commentID).Scan(&retained)
				if !retained {
					t.Fatal("retry did not retain the original dispatch")
				}
			}
			if n := countTasks(); n != 1 {
				t.Fatalf("dispatch count = %d, want 1", n)
			}
			requireActiveWait()
		})
	}
}
