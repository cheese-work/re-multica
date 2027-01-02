package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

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
	for _, scenario := range []string{"lost delivery claim", "concurrent delivery", "wakeup storage failure", "covered delivery storage failure", "edited comment", "deleted comment", "overdue wakeup", "member mention on done", "member mention on backlog", "backlog handoff", "covered delivery after close", "no originator", "no originator on done", "backlog without originator", "joined check", "joined cancelled check", "cancelled check", "failed check", "proof instruction", "refused enqueue", "missing wakeup", "expired wakeup", "finished without proof"} {
		t.Run(scenario, func(t *testing.T) {
			runtimeID := dbfx.Runtime(t, "dispatch follow-up runtime")
			agentID := dbfx.Agent(t, "dispatch follow-up reviewer", runtimeID)
			issueCols := testutil.Cols{"status": "in_progress", "assignee_type": "agent", "assignee_id": agentID}
			if scenario == "refused enqueue" {
				issueCols["project_id"] = dbfx.Project(t, "Restricted handoff", testutil.Cols{"visibility": "private"})
			}
			switch scenario {
			case "member mention on done", "no originator on done":
				issueCols["status"] = "done"
			case "member mention on backlog", "backlog handoff", "backlog without originator":
				issueCols["status"] = "backlog"
			}
			issueID := dbfx.Issue(t, "dispatch follow-up", issueCols)
			content := "[@Reviewer](mention://agent/" + agentID + ") Review the submitted revision and return the exact-head verdict."
			commentCols := testutil.Cols{}
			if scenario == "no originator" || scenario == "no originator on done" || scenario == "backlog without originator" {
				authorID := dbfx.Agent(t, "delegating agent", runtimeID)
				commentCols = testutil.Cols{"author_type": "agent", "author_id": authorID}
				dbfx.Exec(t, "UPDATE agent SET permission_mode='public_to' WHERE id=$1", agentID)
				dbfx.Exec(t, "INSERT INTO agent_invocation_target (agent_id, target_type, target_id) VALUES ($1, 'workspace', $2)", agentID, testWorkspaceID)
				dbfx.Cleanup(t, "DELETE FROM agent_invocation_target WHERE agent_id=$1", agentID)
			}
			if scenario == "backlog handoff" {
				authorID := dbfx.Agent(t, "delegating agent", runtimeID)
				sourceTaskID := dbfx.Task(t, authorID, testutil.Cols{
					"runtime_id": runtimeID, "issue_id": issueID, "status": "completed",
					"originator_user_id": testUserID, "accountable_user_id": testUserID,
				})
				commentCols = testutil.Cols{"author_type": "agent", "author_id": authorID, "source_task_id": sourceTaskID}
			}
			commentID := dbfx.Comment(t, issueID, content, commentCols)
			t.Cleanup(func() {
				_, _ = testPool.Exec(context.Background(), "DELETE FROM issue_wakeup_receipt WHERE wakeup_id IN (SELECT id FROM issue_wakeup WHERE issue_id=$1)", issueID)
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
				dbfx.QueryRow(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2
					AND trigger_comment_id=$3 AND context->>'wakeup_id' IS NULL`, issueID, agentID, commentID).Scan(&n)
				return n
			}
			requireActiveWait := func() {
				t.Helper()
				var n int
				dbfx.QueryRow(t, `SELECT count(*) FROM issue_wakeup
					WHERE issue_id=$1 AND agent_id=$2 AND parent_comment_id=$3
					AND enabled AND next_fire_at > clock_timestamp() AND instruction <> ''
					AND (expires_at IS NULL OR expires_at > clock_timestamp())`, issueID, agentID, commentID).Scan(&n)
				if n != 1 {
					t.Fatalf("active follow-up waits = %d, want 1", n)
				}
			}

			requireNoActiveWait := func() {
				t.Helper()
				var armed int
				dbfx.QueryRow(t, "SELECT count(*) FROM issue_wakeup WHERE issue_id=$1 AND enabled", issueID).Scan(&armed)
				if armed != 0 {
					t.Fatalf("issue has %d armed waits, want none", armed)
				}
			}

			switch scenario {
			case "member mention on done", "member mention on backlog":
				if status := dispatch(); status != DispatchQueued || countTasks() != 1 {
					t.Fatalf("dispatch = %s with %d tasks, want queued with one task", status, countTasks())
				}
				requireNoActiveWait()
				return
			case "no originator", "no originator on done":
				status, reason := h.resolveCommentTriggerEnqueue(t.Context(), issue,
					commentAgentTrigger{Agent: agent, Source: commentTriggerSourceMentionAgent}, source)
				if status != DispatchQueued || reason != "untracked_no_member_sponsor" || countTasks() != 1 {
					t.Fatalf("dispatch = %s / %s with %d tasks, want queued / untracked_no_member_sponsor with one task", status, reason, countTasks())
				}
				requireNoActiveWait()
				return
			case "backlog handoff", "backlog without originator", "refused enqueue":
				if status := dispatch(); status != DispatchBlocked || countTasks() != 0 {
					t.Fatalf("dispatch = %s with %d tasks, want blocked and zero tasks", status, countTasks())
				}
				requireNoActiveWait()
				return
			case "covered delivery after close":
				if status := dispatch(); status != DispatchQueued {
					t.Fatalf("initial delivery = %s, want queued", status)
				}
				requireActiveWait()
				dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', dispatched_at=now(), started_at=now(), completed_at=now(),
					delivered_comment_ids=ARRAY[trigger_comment_id] WHERE issue_id=$1 AND trigger_comment_id=$2`, issueID, commentID)
				testutil.Call(t, h.UpdateIssue, withURLParam(newRequest(http.MethodPut, "/api/issues/"+issueID,
					map[string]any{"status": "done"}), "id", issueID)).Want(http.StatusOK)
				retry, err := h.Queries.TryClaimCommentDeliveryObligation(t.Context(), db.TryClaimCommentDeliveryObligationParams{
					WorkspaceID: issue.WorkspaceID, CommentID: source.Comment.ID,
					AgentID: agent.ID, CommentRevision: source.Comment.Revision,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := h.drainCommentDeliveryObligation(t.Context(), retry); err != nil {
					t.Fatal(err)
				}
				var pending int
				dbfx.QueryRow(t, "SELECT count(*) FROM comment_delivery_obligation WHERE comment_id=$1", commentID).Scan(&pending)
				if n := countTasks(); pending != 0 || n != 1 {
					t.Fatalf("after drain: %d obligations, %d tasks, want zero obligations and one task", pending, n)
				}
				requireNoActiveWait()
				return
			case "proof instruction":
				if status := dispatch(); status != DispatchQueued {
					t.Fatalf("dispatch = %s, want queued", status)
				}
				var instruction string
				dbfx.QueryRow(t, "SELECT instruction FROM issue_wakeup WHERE issue_id=$1", issueID).Scan(&instruction)
				if !strings.Contains(instruction, "disable this wait") {
					t.Fatalf("proof instruction does not say to disable this wait: %q", instruction)
				}
				return
			case "joined check", "joined cancelled check", "cancelled check", "failed check":
				if status := dispatch(); status != DispatchQueued {
					t.Fatalf("initial delivery = %s, want queued", status)
				}
				dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed', started_at=now(), completed_at=now() WHERE issue_id=$1", issueID)
				joined := strings.HasPrefix(scenario, "joined")
				var checkID string
				if joined {
					checkID = dbfx.Task(t, agentID, testutil.Cols{
						"runtime_id": runtimeID, "issue_id": issueID,
						"originator_user_id": testUserID, "accountable_user_id": testUserID,
					})
				}
				dbfx.Exec(t, "UPDATE issue_wakeup SET next_fire_at=now() - interval '1 minute' WHERE issue_id=$1", issueID)
				svc := service.IssueWakeupService{Tasks: h.TaskService}
				tick := func() {
					t.Helper()
					if err := svc.TickWorkspaces(t.Context(), issue.WorkspaceID); err != nil {
						t.Fatal(err)
					}
				}
				tick()
				if joined {
					dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched', dispatched_at=now() WHERE id=$1", checkID)
					task, err := h.Queries.GetAgentTask(t.Context(), parseUUID(checkID))
					if err != nil {
						t.Fatal(err)
					}
					joinedContext, err := svc.JoinWaitingWakeups(t.Context(), task)
					if err != nil || !strings.Contains(service.JoinedWakeupNotes(joinedContext), "linked delegation") {
						t.Fatalf("queued run did not take the follow-up: %s, %v", service.JoinedWakeupNotes(joinedContext), err)
					}
					dbfx.Exec(t, "UPDATE agent_task_queue SET status='running', started_at=now() WHERE id=$1", checkID)
					tick()
					var tracking bool
					dbfx.QueryRow(t, "SELECT enabled AND next_fire_at IS NULL FROM issue_wakeup WHERE issue_id=$1", issueID).Scan(&tracking)
					if !tracking {
						t.Fatal("joined follow-up lost tracking before its run ended")
					}
				} else if err := testPool.QueryRow(t.Context(), "SELECT id::text FROM agent_task_queue WHERE issue_id=$1 AND status='queued' AND context ? 'wakeup_id'", issueID).Scan(&checkID); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(scenario, "cancelled") {
					if _, err := h.TaskService.CancelTaskWithResult(t.Context(), parseUUID(checkID), service.CancelTaskOptions{
						UserInitiated: true, CancelledBy: service.TaskCancellationActor{Type: "member", ID: parseUUID(testUserID)},
					}); err != nil {
						t.Fatal(err)
					}
					tick()
					requireNoActiveWait()
					var disabled bool
					dbfx.QueryRow(t, "SELECT disabled_at IS NOT NULL FROM issue_wakeup WHERE issue_id=$1", issueID).Scan(&disabled)
					if !disabled {
						t.Fatal("human cancellation did not retire the follow-up")
					}
					return
				}
				endStatus := "completed"
				if scenario == "failed check" {
					endStatus = "failed"
				}
				dbfx.Exec(t, "UPDATE agent_task_queue SET status=$2, completed_at=now() WHERE id=$1", checkID, endStatus)
				task, err := h.Queries.GetAgentTask(t.Context(), parseUUID(checkID))
				if err != nil {
					t.Fatal(err)
				}
				if err := svc.RecoverFinishedIssue(t.Context(), task); err != nil {
					t.Fatal(err)
				}
				tick()
				requireActiveWait()
				return
			case "missing wakeup", "expired wakeup", "finished without proof":
				if status := dispatch(); status != DispatchQueued {
					t.Fatalf("initial delivery = %s, want queued", status)
				}
				requireActiveWait()
				dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', dispatched_at=now(), started_at=now(), completed_at=now(),
					delivered_comment_ids=ARRAY[trigger_comment_id] WHERE issue_id=$1`, issueID)
				svc := service.IssueWakeupService{Tasks: h.TaskService}
				if scenario == "finished without proof" {
					for attempt := 1; attempt <= 3; attempt++ {
						requireActiveWait()
						dbfx.Exec(t, "UPDATE issue_wakeup SET next_fire_at=now() - interval '1 minute' WHERE issue_id=$1", issueID)
						if err := svc.TickWorkspaces(t.Context(), issue.WorkspaceID); err != nil {
							t.Fatal(err)
						}
						var followupID string
						err := testPool.QueryRow(t.Context(), `UPDATE agent_task_queue SET status='completed', completed_at=now()
							WHERE issue_id=$1 AND status='queued' AND context ? 'wakeup_id' RETURNING id::text`, issueID).Scan(&followupID)
						if err != nil {
							t.Fatalf("follow-up %d was not queued: %v", attempt, err)
						}
						task, err := h.Queries.GetAgentTask(t.Context(), parseUUID(followupID))
						if err != nil {
							t.Fatal(err)
						}
						// Retrying the terminal notification must preserve one next wait.
						for range 2 {
							if err := svc.RecoverFinishedIssue(t.Context(), task); err != nil {
								t.Fatal(err)
							}
						}
					}
					if status := dispatch(); status != DispatchCoalesced {
						t.Fatalf("delivery after the follow-up cap = %s, want coalesced", status)
					}
					var capped bool
					dbfx.QueryRow(t, `SELECT NOT enabled AND fire_count=3 AND paused_reason='max_fires'
						FROM issue_wakeup WHERE issue_id=$1`, issueID).Scan(&capped)
					if n := countTasks(); !capped || n != 1 {
						t.Fatalf("follow-up cap = %t, original dispatch count = %d, want true and 1", capped, n)
					}
					return
				} else {
					if scenario == "missing wakeup" {
						dbfx.Exec(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issueID)
					} else {
						dbfx.Exec(t, "UPDATE issue_wakeup SET expires_at=now() - interval '1 minute' WHERE issue_id=$1", issueID)
						if err := svc.TickWorkspaces(t.Context(), issue.WorkspaceID); err != nil {
							t.Fatal(err)
						}
					}
					for range 2 {
						if status := dispatch(); status != DispatchCoalesced {
							t.Fatalf("covered delivery replay = %s, want coalesced", status)
						}
					}
				}
			case "lost delivery claim":
				obligation, err := h.Queries.UpsertCommentDeliveryObligation(t.Context(), db.UpsertCommentDeliveryObligationParams{
					WorkspaceID: issue.WorkspaceID, CommentID: source.Comment.ID, AgentID: agent.ID,
					SourceRevision: source.Comment.Revision, SourceContent: content,
					ActorType: source.ActorType, ActorID: parseUUID(source.ActorID),
				})
				if err != nil {
					t.Fatal(err)
				}
				claimed, err := h.Queries.TryClaimCommentDeliveryObligation(t.Context(), db.TryClaimCommentDeliveryObligationParams{
					WorkspaceID: issue.WorkspaceID, CommentID: source.Comment.ID,
					AgentID: agent.ID, CommentRevision: obligation.CommentRevision,
				})
				if err != nil {
					t.Fatal(err)
				}
				dbfx.Exec(t, "UPDATE comment_delivery_obligation SET lease_until=lease_until + interval '1 minute' WHERE comment_id=$1", commentID)
				svc := service.IssueWakeupService{Tasks: h.TaskService}
				if err := svc.ArmCommentDispatchFollowup(t.Context(), claimed, claimed.ActorID); err == nil {
					t.Fatal("stale claim accepted when arming follow-up")
				}
				var retained bool
				dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM comment_delivery_obligation WHERE comment_id=$1)", commentID).Scan(&retained)
				if !retained {
					t.Fatal("lost claim removed the current delivery obligation")
				}
				return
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
			case "wakeup storage failure", "covered delivery storage failure":
				covered := scenario == "covered delivery storage failure"
				wantTasks := 0
				if covered {
					// Simulate a delivery completed before the follow-up was armed.
					dbfx.Exec(t, `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, trigger_comment_id,
						delivered_comment_ids, status, priority, dispatched_at, started_at, completed_at)
						VALUES ($1, $2, $3, $4, ARRAY[$4::uuid], 'completed', 0, now(), now(), now())`,
						agentID, runtimeID, issueID, commentID)
					wantTasks = 1
				}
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
				if status, n := dispatch(), countTasks(); status != DispatchDeferred || n != wantTasks {
					t.Fatalf("wakeup write failure returned %s and created %d tasks", status, n)
				}
				ddl(removeFault)
				dbfx.Exec(t, "UPDATE comment_delivery_obligation SET next_attempt_at=now() WHERE comment_id=$1", commentID)
				if covered {
					// Replay the exact durable input via the background path.
					retry, err := h.Queries.TryClaimCommentDeliveryObligation(t.Context(), db.TryClaimCommentDeliveryObligationParams{
						WorkspaceID: issue.WorkspaceID, CommentID: source.Comment.ID,
						AgentID: agent.ID, CommentRevision: source.Comment.Revision,
					})
					if err != nil {
						t.Fatal(err)
					}
					if err := h.drainCommentDeliveryObligation(t.Context(), retry); err != nil {
						t.Fatal(err)
					}
					var pending int
					dbfx.QueryRow(t, "SELECT count(*) FROM comment_delivery_obligation WHERE comment_id=$1", commentID).Scan(&pending)
					if pending != 0 {
						t.Fatalf("covered delivery left %d obligations", pending)
					}
				} else {
					dispatch()
				}
			case "edited comment", "deleted comment":
				if status := dispatch(); status != DispatchQueued {
					t.Fatalf("initial delivery = %s, want queued", status)
				}
				requireActiveWait()
				var oldWait string
				dbfx.QueryRow(t, "SELECT id::text FROM issue_wakeup WHERE parent_comment_id=$1", commentID).Scan(&oldWait)
				path := "/api/comments/" + commentID
				wantChecks := 0
				if scenario == "edited comment" {
					testutil.Call(t, h.UpdateComment, withURLParam(newRequest(http.MethodPatch, path,
						map[string]any{"content": content + " Include the commit SHA."}), "commentId", commentID)).Want(http.StatusOK)
					requireActiveWait()
					wantChecks = 1
				} else {
					testutil.Call(t, h.DeleteComment, withURLParam(newRequest(http.MethodDelete, path, nil), "commentId", commentID)).Want(http.StatusNoContent)
				}
				var retired bool
				dbfx.QueryRow(t, "SELECT NOT enabled AND disabled_at IS NOT NULL FROM issue_wakeup WHERE id=$1", oldWait).Scan(&retired)
				if !retired {
					t.Fatal("original follow-up still armed after comment mutation")
				}
				dbfx.Exec(t, `UPDATE issue_wakeup SET next_fire_at=clock_timestamp() - interval '1 minute' WHERE issue_id=$1`, issueID)
				// Leave the scheduler a free pending slot, without changing the waits.
				dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', dispatched_at=now(), started_at=now(), completed_at=now()
					WHERE issue_id=$1 AND status IN ('queued','deferred')`, issueID)
				svc := service.IssueWakeupService{Tasks: h.TaskService}
				if err := svc.TickWorkspaces(t.Context(), issue.WorkspaceID); err != nil {
					t.Fatal(err)
				}
				var checks, obsolete int
				dbfx.QueryRow(t, `SELECT count(*), count(*) FILTER (WHERE context->>'wakeup_id'=$2)
					FROM agent_task_queue WHERE issue_id=$1 AND context->>'wakeup_id' IS NOT NULL`, issueID, oldWait).Scan(&checks, &obsolete)
				if checks != wantChecks || obsolete != 0 {
					t.Fatalf("follow-up runs = %d (%d obsolete), want %d with none obsolete", checks, obsolete, wantChecks)
				}
				return
			case "overdue wakeup":
				if status := dispatch(); status != DispatchQueued {
					t.Fatalf("initial delivery = %s, want queued", status)
				}
				requireActiveWait()
				var originalTaskID string
				dbfx.QueryRow(t, "SELECT id::text FROM agent_task_queue WHERE issue_id=$1 AND trigger_comment_id=$2", issueID, commentID).Scan(&originalTaskID)
				dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', dispatched_at=now(), started_at=now(), completed_at=now(),
					delivered_comment_ids=ARRAY[trigger_comment_id] WHERE id=$1`, originalTaskID)
				var wakeupID string
				var due time.Time
				var revision int64
				dbfx.QueryRow(t, `UPDATE issue_wakeup SET next_fire_at=clock_timestamp() - interval '1 minute'
					WHERE issue_id=$1 RETURNING id::text, next_fire_at, revision`, issueID).Scan(&wakeupID, &due, &revision)
				if status := dispatch(); status != DispatchCoalesced {
					t.Fatalf("overdue delivery replay = %s, want coalesced", status)
				}
				var dueUnchanged bool
				dbfx.QueryRow(t, `SELECT enabled AND next_fire_at=$2 AND revision=$3 FROM issue_wakeup WHERE id=$1`,
					wakeupID, due, revision).Scan(&dueUnchanged)
				if !dueUnchanged {
					t.Fatal("delivery replay changed the overdue schedule")
				}
				svc := service.IssueWakeupService{Tasks: h.TaskService}
				if err := svc.TickWorkspaces(t.Context(), issue.WorkspaceID); err != nil {
					t.Fatal(err)
				}
				if status := dispatch(); status != DispatchCoalesced {
					t.Fatalf("delivery replay after the check fired = %s, want coalesced", status)
				}
				if err := svc.TickWorkspaces(t.Context(), issue.WorkspaceID); err != nil {
					t.Fatal(err)
				}
				var checks, queued int
				dbfx.QueryRow(t, `SELECT count(*), count(*) FILTER (WHERE status='queued') FROM agent_task_queue
					WHERE issue_id=$1 AND agent_id=$2 AND context->>'wakeup_id'=$3`,
					issueID, agentID, wakeupID).Scan(&checks, &queued)
				if checks != 1 || queued != 1 {
					t.Fatalf("scheduler created %d follow-up checks, %d queued, want one queued check", checks, queued)
				}
				var retained bool
				dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE id=$1 AND trigger_comment_id=$2)", originalTaskID, commentID).Scan(&retained)
				if !retained {
					t.Fatal("retry did not retain the original dispatch")
				}
			}
			if n := countTasks(); n != 1 {
				t.Fatalf("dispatch count = %d, want 1", n)
			}
			if scenario != "overdue wakeup" {
				requireActiveWait()
			}
		})
	}
}
