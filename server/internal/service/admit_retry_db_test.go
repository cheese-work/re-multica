package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// retryableTask inserts a first attempt on an issue or a chat session, one that
// an auto-retry would follow once it fails on a timeout.
func (f admitFixture) retryableTask(t *testing.T, status string, issueID, sessionID any) db.AgentTaskQueue {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(context.Background(), `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, chat_session_id, status, attempt, max_attempts, failure_reason, originator_user_id, accountable_user_id, originator_source)
		SELECT id, runtime_id, $2, $3, $4::text, 1, 3, CASE WHEN $4::text = 'failed' THEN 'timeout' END, $5, $5, 'direct_human' FROM agent WHERE id = $1 RETURNING id`,
		f.agentID, issueID, sessionID, status, f.userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	task, err := f.svc.Queries.GetAgentTask(context.Background(), util.MustParseUUID(id))
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (f admitFixture) failOnTimeout(t *testing.T, task db.AgentTaskQueue) {
	t.Helper()
	if _, err := f.svc.FailTask(context.Background(), task.ID, "timed out", "", "", "", "timeout", false, "", ""); err != nil {
		t.Fatalf("FailTask: %v", err)
	}
}

func (f admitFixture) taskStatus(t *testing.T, id pgtype.UUID) string {
	t.Helper()
	task, err := f.svc.Queries.GetAgentTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return task.Status
}

func (f admitFixture) retries(t *testing.T, parent pgtype.UUID) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM agent_task_queue WHERE parent_task_id = $1`, parent)
}

// A database error during retry admission must not abort the transaction that
// records the parent's failure. The injected error follows the run cap's
// Blocked move, which is rolled back with it.
func TestRunAdmissionDatabaseErrorStillFailsParent(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		inject     bool
	}{{"database error", "todo", true}, {"control", "blocked", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdmitFixture(t, `{"run_cap_7d": 2}`)
			f.completedTask(t, f.issueID, "")
			parent := f.retryableTask(t, "running", f.issueID, nil)
			if tc.inject {
				name := "rc329_fail_" + strings.ReplaceAll(f.issueID, "-", "")
				if err := testutil.ExecDDL(context.Background(), f.pool, fmt.Sprintf(`
					CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $f$
					BEGIN
						IF NEW.issue_id = '%[2]s' THEN RAISE EXCEPTION 'injected admission error'; END IF;
						RETURN NEW;
					END $f$;
					CREATE TRIGGER %[1]s BEFORE INSERT ON activity_log FOR EACH ROW EXECUTE FUNCTION %[1]s()`, name, f.issueID)); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					testutil.ExecDDL(context.Background(), f.pool, fmt.Sprintf(`DROP TRIGGER IF EXISTS %[1]s ON activity_log; DROP FUNCTION IF EXISTS %[1]s()`, name))
				})
			}
			f.failOnTimeout(t, parent)
			if got := f.taskStatus(t, parent.ID); got != "failed" {
				t.Fatalf("parent = %q, want failed", got)
			}
			if n := f.retries(t, parent.ID); n != 0 {
				t.Fatalf("retries = %d, want 0", n)
			}
			if got := f.issue(t, f.issueID).Status; got != tc.want {
				t.Fatalf("issue status = %q, want %q", got, tc.want)
			}
		})
	}
}

// failWorkspaceReadTx fails the first workspace read, the one admission makes,
// with a real database error that aborts the transaction it runs in.
type failWorkspaceReadStarter struct {
	TxStarter
	failed bool
}

func (s *failWorkspaceReadStarter) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.TxStarter.Begin(ctx)
	return &failWorkspaceReadTx{Tx: tx, starter: s}, err
}

type failWorkspaceReadTx struct {
	pgx.Tx
	starter *failWorkspaceReadStarter
}

func (tx *failWorkspaceReadTx) Begin(ctx context.Context) (pgx.Tx, error) {
	sp, err := tx.Tx.Begin(ctx)
	return &failWorkspaceReadTx{Tx: sp, starter: tx.starter}, err
}

func (tx *failWorkspaceReadTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if !tx.starter.failed && strings.Contains(sql, "-- name: GetWorkspace :one") {
		tx.starter.failed = true
		return tx.Tx.QueryRow(ctx, `SELECT 1/0`)
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// A chat task has no issue. When admission refuses its retry or fails, a
// retained supplement goes back to its author.
func TestRunAdmissionRefusedChatRetryReturnsGuidance(t *testing.T) {
	for _, tc := range []struct {
		name, policy      string
		retries, restored int
		dbError, wantErr  bool
	}{
		{name: "paused", policy: `{"paused": true}`, restored: 1},
		{name: "unreadable policy", policy: `{"paused": "yes"}`, restored: 1, wantErr: true},
		{name: "database error", policy: `{}`, restored: 1, dbError: true, wantErr: true},
		{name: "control", policy: `{}`, retries: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdmitFixture(t, tc.policy)
			var sessionID string
			if err := f.pool.QueryRow(context.Background(), `INSERT INTO chat_session (workspace_id, agent_id, creator_id) VALUES ($1, $2, $3) RETURNING id`,
				f.workspaceID, f.agentID, f.userID).Scan(&sessionID); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				for _, table := range []string{"chat_task_supplement", "chat_draft_restore", "chat_message", "agent_task_queue"} {
					f.pool.Exec(context.Background(), `DELETE FROM `+table+` WHERE chat_session_id = $1`, sessionID)
				}
				f.pool.Exec(context.Background(), `DELETE FROM chat_session WHERE id = $1`, sessionID)
			})

			injectError := func() {
				if tc.dbError {
					f.svc.TxStarter = &failWorkspaceReadStarter{TxStarter: f.pool}
				}
			}
			injectError()
			running := f.retryableTask(t, "running", nil, sessionID)
			f.failOnTimeout(t, running)
			if got := f.taskStatus(t, running.ID); got != "failed" {
				t.Fatalf("parent = %q, want failed", got)
			}
			if n := f.retries(t, running.ID); n != tc.retries {
				t.Fatalf("FailTask retries = %d, want %d", n, tc.retries)
			}
			f.exec(t, `UPDATE agent_task_queue SET status = 'cancelled' WHERE chat_session_id = $1 AND status = 'queued'`, sessionID)

			// The sweeper path retained the supplement before asking for a retry.
			swept := f.retryableTask(t, "failed", nil, sessionID)
			f.exec(t, `WITH m AS (INSERT INTO chat_message (chat_session_id, task_id, role, content) VALUES ($1, $2, 'user', 'and this') RETURNING id)
				INSERT INTO chat_task_supplement (task_id, message_id, chat_session_id, workspace_id, author_id, status)
				SELECT $2, id, $1, $3, $4, 'withdrawn' FROM m`, sessionID, swept.ID, f.workspaceID, f.userID)
			injectError()
			child, err := f.svc.MaybeRetryFailedTask(context.Background(), swept)
			if (err != nil) != tc.wantErr {
				t.Fatalf("MaybeRetryFailedTask error = %v, want error %v", err, tc.wantErr)
			}
			if (child != nil) != (tc.retries == 1) {
				t.Fatalf("MaybeRetryFailedTask child = %v, want %d", child, tc.retries)
			}
			if n := f.count(t, `SELECT count(*) FROM chat_draft_restore WHERE chat_session_id = $1`, sessionID); n != tc.restored {
				t.Fatalf("restored drafts = %d, want %d", n, tc.restored)
			}
		})
	}
}

// behindLock runs run while a transaction holds lockSQL's row lock. Once run is
// waiting for it, meanwhile is applied and the transaction commits.
func (f admitFixture) behindLock(t *testing.T, lockSQL, id string, meanwhile, run func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	defer func() { <-done }()
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, lockSQL, id); err != nil {
		close(done)
		t.Fatal(err)
	}
	var xid string
	if err := tx.QueryRow(ctx, `SELECT pg_current_xact_id()::xid::text`).Scan(&xid); err != nil {
		close(done)
		t.Fatal(err)
	}
	go func() {
		defer close(done)
		run()
	}()
	for f.rowWaiters(t, xid) == 0 {
		select {
		case <-done:
			t.Fatal("run finished without waiting for the row lock")
		case <-ctx.Done():
			t.Fatalf("run never waited for the row lock: %v", ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	meanwhile()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// An accepted comment is admitted on the head read with its write, not the one
// read before waiting for the owner locks.
func TestRunAdmissionAcceptedCommentUsesWriteHead(t *testing.T) {
	for _, tc := range []struct {
		name, newHead string
		want          dispatch.ReasonCode
	}{{"head moved", "head-2", ""}, {"control", "head-1", dispatch.ReasonHeadAnswered}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdmitFixture(t, `{"head_answered": true}`)
			ctx := context.Background()
			f.linkPR(t, "head-1")
			var answeredID string
			if err := f.pool.QueryRow(ctx, `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, completed_at, context)
				SELECT id, runtime_id, $2, 'completed', now(), '{"head_sha": "head-1"}' FROM agent WHERE id = $1 RETURNING id`, f.agentID, f.issueID).Scan(&answeredID); err != nil {
				t.Fatal(err)
			}
			f.exec(t, `INSERT INTO comment (issue_id, author_type, author_id, content, workspace_id, source_task_id)
				VALUES ($1, 'agent', $2, 'reviewed', $3, $4)`, f.issueID, f.agentID, f.workspaceID, answeredID)

			requester := util.MustParseUUID(f.newAgent(t, " requester"))
			ws, agent := util.MustParseUUID(f.workspaceID), util.MustParseUUID(f.agentID)
			var commentID pgtype.UUID
			var revision int64
			if err := f.pool.QueryRow(ctx, `INSERT INTO comment (issue_id, author_type, author_id, content, workspace_id)
				VALUES ($1, 'agent', $2, 'please review', $3) RETURNING id, revision`, f.issueID, requester, f.workspaceID).Scan(&commentID, &revision); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.Queries.UpsertCommentDeliveryObligation(ctx, db.UpsertCommentDeliveryObligationParams{
				AgentID: agent, WorkspaceID: ws, CommentID: commentID, SourceRevision: revision, SourceContent: "please review",
				ActorType: "agent", ActorID: requester, OriginatorUserID: util.MustParseUUID(f.userID),
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				f.pool.Exec(context.Background(), `DELETE FROM comment_delivery_obligation WHERE comment_id = $1`, commentID)
			})
			f.exec(t, `UPDATE comment_delivery_obligation SET lease_until = now() + interval '5 minutes' WHERE comment_id = $1`, commentID)
			accepted, err := f.svc.Queries.GetCommentDeliveryObligation(ctx, db.GetCommentDeliveryObligationParams{WorkspaceID: ws, CommentID: commentID, AgentID: agent})
			if err != nil {
				t.Fatal(err)
			}
			issue := f.issue(t, f.issueID)
			var enqueueErr error
			f.behindLock(t, `SELECT id FROM agent WHERE id = $1 FOR UPDATE`, f.agentID, func() {
				f.exec(t, `UPDATE github_pull_request SET head_sha = $2 WHERE workspace_id = $1`, f.workspaceID, tc.newHead)
			}, func() {
				_, enqueueErr = f.svc.EnqueueAcceptedComment(ctx, issue, accepted, false, pgtype.UUID{}, OriginNamed)
			})
			wantReason(t, enqueueErr, tc.want)
		})
	}
}

// A run cap must not reopen an issue that was closed while the cap was applied.
func TestRunAdmissionRunCapKeepsConcurrentClose(t *testing.T) {
	for _, tc := range []struct{ name, set, want string }{{"closed meanwhile", "done", "done"}, {"control", "todo", "blocked"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdmitFixture(t, `{"run_cap_7d": 1}`)
			f.completedTask(t, f.issueID, "")
			issue := f.issue(t, f.issueID)
			var enqueueErr error
			f.behindLock(t, `UPDATE issue SET status = '`+tc.set+`' WHERE id = $1`, f.issueID, func() {}, func() {
				_, enqueueErr = f.svc.EnqueueTaskForIssue(context.Background(), issue)
			})
			wantReason(t, enqueueErr, dispatch.ReasonRunCap)
			if got := f.issue(t, f.issueID).Status; got != tc.want {
				t.Fatalf("issue status = %q, want %q", got, tc.want)
			}
		})
	}
}
