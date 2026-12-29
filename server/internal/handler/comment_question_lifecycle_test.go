package handler

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// Direct status writes exercise the shared persistence boundary used by every caller.
func TestIssueClosureClosesQuestion(t *testing.T) {
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)
	question := askExportQuestion(t, f)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
	dbfx.Cleanup(t, `DELETE FROM inbox_item WHERE issue_id = $1`, f.issueID)
	dbfx.Exec(t, `INSERT INTO inbox_item (id, workspace_id, recipient_type, recipient_id, type, severity, issue_id, title, body, actor_type, actor_id, details)
 VALUES ($1, $2, 'member', $3, 'agent_question', 'action_required', $4, 'question', 'body', 'agent', $5, jsonb_build_object('comment_id', $6::text))`,
		uuidToString(dbid.NewV7()), testWorkspaceID, testUserID, f.issueID, f.agentID, question.ID)
	dbfx.Exec(t, `UPDATE issue SET status = 'done' WHERE id = $1`, f.issueID)
	closed, err := testHandler.Queries.GetComment(context.Background(), parseUUID(question.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !closed.QuestionAnsweredAt.Valid || closed.QuestionAnswerCommentID.Valid {
		t.Fatal("closing the issue must close the card without an answer")
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM inbox_item WHERE issue_id = $1 AND type = 'question_follow_up' AND NOT archived AND NOT read`, f.issueID); n != 1 {
		t.Fatalf("want one inbox follow-up, got %d", n)
	}
	if n := questionTaskCount(t, f.issueID, f.agentID); n != 0 {
		t.Fatalf("closure started %d runs", n)
	}
	resp := commentToResponse(closed, nil, nil)
	if !resp.QuestionClosedByIssue || resp.QuestionDismissed {
		t.Fatal("system closure must not look like a human dismissal")
	}
	dismissQuestion(t, question.ID).Want(http.StatusConflict)
	dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
	reopened, err := testHandler.Queries.GetComment(context.Background(), parseUUID(question.ID))
	if err != nil {
		t.Fatal(err)
	}
	if reopened.QuestionAnsweredAt.Valid {
		t.Fatal("reopening the issue must reopen its automatically closed question")
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM inbox_item WHERE issue_id = $1 AND type = 'agent_question' AND NOT archived`, f.issueID); n != 1 {
		t.Fatalf("want restored question reminder, got %d", n)
	}
	// A later human dismissal must not inherit the old system reopen marker.
	dismissQuestion(t, question.ID).Want(http.StatusOK)
	for _, status := range []string{"cancelled", "in_progress"} {
		dbfx.Exec(t, `UPDATE issue SET status=$2 WHERE id=$1`, f.issueID, status)
	}
	row, err := testHandler.Queries.GetComment(t.Context(), parseUUID(question.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !questionDismissed(row) || questionClosedByIssue(row) {
		t.Fatal("human dismissal was undone on a later reopen")
	}
}

func TestIssueQuestionLifecyclePreservesHumanClosures(t *testing.T) {
	for _, kind := range []string{"answered", "dismissed"} {
		t.Run(kind, func(t *testing.T) {
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)
			question := askExportQuestion(t, f)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
			if kind == "answered" {
				answerExportQuestion(t, question.ID).Want(http.StatusCreated)
			} else {
				dismissQuestion(t, question.ID).Want(http.StatusOK)
			}
			before, err := testHandler.Queries.GetComment(t.Context(), parseUUID(question.ID))
			if err != nil {
				t.Fatal(err)
			}
			for _, status := range []string{"done", "cancelled", "in_progress"} {
				dbfx.Exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, f.issueID, status)
			}
			after, err := testHandler.Queries.GetComment(t.Context(), parseUUID(question.ID))
			if err != nil {
				t.Fatal(err)
			}
			if !after.QuestionAnsweredAt.Valid || after.QuestionAnswerCommentID != before.QuestionAnswerCommentID || after.Revision != before.Revision {
				t.Fatal("issue transitions changed a human-closed question")
			}
			if questionClosedByIssue(after) {
				t.Fatal("human closure acquired system provenance")
			}
		})
	}
}

func TestIssueQuestionLifecycleCancelCustomAndRollback(t *testing.T) {
	dbfx.Exec(t, `INSERT INTO issue_status (workspace_id,key,name,category,color,position) VALUES ($1,'rc910_closed','Closed','closed','#888888',99)`, testWorkspaceID)
	dbfx.Cleanup(t, `DELETE FROM issue_status WHERE workspace_id=$1 AND key='rc910_closed'`, testWorkspaceID)
	for _, status := range []string{"cancelled", "rc910_closed"} {
		t.Run(status, func(t *testing.T) {
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)
			question := askExportQuestion(t, f)
			tx, err := testPool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err = tx.Exec(t.Context(), `UPDATE issue SET status=$2 WHERE id=$1`, f.issueID, status); err != nil {
				t.Fatal(err)
			}
			var closed bool
			if err = tx.QueryRow(t.Context(), `SELECT question_answered_at IS NOT NULL FROM comment WHERE id=$1`, question.ID).Scan(&closed); err != nil {
				t.Fatal(err)
			}
			if !closed {
				t.Fatal("card must close inside the status transaction")
			}
			if err = tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			row, err := testHandler.Queries.GetComment(t.Context(), parseUUID(question.ID))
			if err != nil {
				t.Fatal(err)
			}
			if row.QuestionAnsweredAt.Valid {
				t.Fatal("rolled back status left a closed card")
			}
			dbfx.Exec(t, `UPDATE issue SET status=$2 WHERE id=$1`, f.issueID, status)
			row, err = testHandler.Queries.GetComment(t.Context(), parseUUID(question.ID))
			if err != nil {
				t.Fatal(err)
			}
			if !questionClosedByIssue(row) {
				t.Fatal("cancel did not close question")
			}
			dbfx.Exec(t, `UPDATE issue SET status='todo' WHERE id=$1`, f.issueID)
			row, err = testHandler.Queries.GetComment(t.Context(), parseUUID(question.ID))
			if err != nil {
				t.Fatal(err)
			}
			if row.QuestionAnsweredAt.Valid {
				t.Fatal("cancelled question did not reopen")
			}
		})
	}
}

func TestIssueQuestionLifecycleConcurrentCloses(t *testing.T) {
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)
	question := askExportQuestion(t, f)
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, status := range []string{"done", "cancelled"} {
		wg.Add(1)
		go func(status string) {
			defer wg.Done()
			<-start
			_, err := testPool.Exec(t.Context(), `UPDATE issue SET status=$2 WHERE id=$1`, f.issueID, status)
			errs <- err
		}(status)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	row, err := testHandler.Queries.GetComment(t.Context(), parseUUID(question.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !questionClosedByIssue(row) || row.Revision != 2 {
		t.Fatalf("two closes must close the card exactly once: revision=%d", row.Revision)
	}
	dbfx.Exec(t, `UPDATE issue SET status='in_progress' WHERE id=$1`, f.issueID)
	row, err = testHandler.Queries.GetComment(t.Context(), parseUUID(question.ID))
	if err != nil {
		t.Fatal(err)
	}
	if row.QuestionAnsweredAt.Valid {
		t.Fatal("card must reopen after concurrent closes")
	}
}

func TestQuestionAskedAfterIssueCloses(t *testing.T) {
	dbfx.Exec(t, "INSERT INTO issue_status (workspace_id,key,name,category,color,position) VALUES ($1,'rc1118_closed','Closed','closed','#888888',99)", testWorkspaceID)
	dbfx.Cleanup(t, "DELETE FROM issue_status WHERE workspace_id=$1 AND key='rc1118_closed'", testWorkspaceID)
	for _, status := range []string{"done", "cancelled", "rc1118_closed"} {
		t.Run(status, func(t *testing.T) {
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)
			dbfx.Exec(t, "UPDATE issue SET status=$2 WHERE id=$1", f.issueID, status)

			question := askExportQuestion(t, f)
			if !question.QuestionClosedByIssue || question.QuestionDismissed {
				t.Fatal("a new question on a closed issue must be system-closed")
			}
			if got := issueStatusOf(t, f.issueID); got != status {
				t.Fatalf("issue status = %q, want %q", got, status)
			}
			assertQuestionReopensWithIssue(t, f.issueID, question.ID)
		})
	}
}

func TestAnswerRemovalAfterIssueCloses(t *testing.T) {
	for _, mode := range []string{"delete", "withdraw"} {
		t.Run(mode, func(t *testing.T) {
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)
			dbfx.Cleanup(t, "DELETE FROM inbox_item WHERE issue_id = $1", f.issueID)
			question := askExportQuestion(t, f)
			dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1", f.taskID)

			var answered AnswerCommentQuestionResponse
			answerExportQuestion(t, question.ID).Want(http.StatusCreated).JSON(&answered)
			issue, err := testHandler.Queries.GetIssue(t.Context(), parseUUID(f.issueID))
			if err != nil {
				t.Fatal(err)
			}
			// Withdrawal runs with the state observed before the issue closed.
			answer, err := testHandler.Queries.GetComment(t.Context(), parseUUID(answered.Answer.ID))
			if err != nil {
				t.Fatal(err)
			}
			dbfx.Exec(t, "UPDATE issue SET status='done' WHERE id=$1", f.issueID)
			dbfx.Exec(t, "UPDATE agent_task_queue SET status='cancelled', completed_at=now() WHERE trigger_comment_id=$1", answer.ID)

			// An answer can leave an archived reminder or, before its start
			// succeeds, a reminder that has never been retired.
			dbfx.Exec(t, "INSERT INTO inbox_item (id, workspace_id, recipient_type, recipient_id, type, severity, issue_id, title, body, actor_type, actor_id, details, archived) VALUES ($1, $2, 'member', $3, 'agent_question', 'action_required', $4, 'question', 'body', 'agent', $5, jsonb_build_object('comment_id', $6::text), $7)",
				uuidToString(dbid.NewV7()), testWorkspaceID, testUserID, f.issueID, f.agentID, question.ID, mode == "delete")
			if mode == "delete" {
				req := newRequest(http.MethodDelete, "/api/comments/"+answered.Answer.ID, nil)
				testutil.Call(t, testHandler.DeleteComment, withURLParam(req, "commentId", answered.Answer.ID)).Want(http.StatusNoContent)
			} else if _, err := testHandler.withdrawQuestionAnswer(t.Context(), issue, questionAgent(t, f.agentID), answer, reparkGuard(t.Context(), issue, &parkedAgain{})); err != nil {
				t.Fatal(err)
			}

			row, err := testHandler.Queries.GetComment(t.Context(), parseUUID(question.ID))
			if err != nil {
				t.Fatal(err)
			}
			if !questionClosedByIssue(row) || row.QuestionAnswerCommentID.Valid {
				t.Fatal("removing the answer must leave a system-closed question without an answer")
			}
			if n := dbfx.Count(t, "SELECT count(*) FROM inbox_item WHERE issue_id=$1 AND type='agent_question' AND NOT archived", f.issueID); n != 0 {
				t.Fatalf("a closed issue has %d active question reminders", n)
			}
			if got := issueStatusOf(t, f.issueID); got != "done" {
				t.Fatalf("issue status = %q, want done", got)
			}
			assertQuestionReopensWithIssue(t, f.issueID, question.ID)
			if n := dbfx.Count(t, "SELECT count(*) FROM inbox_item WHERE issue_id=$1 AND type='agent_question' AND NOT archived", f.issueID); n != 1 {
				t.Fatalf("reopened issue has %d active question reminders, want 1", n)
			}
		})
	}
}

func assertQuestionReopensWithIssue(t *testing.T, issueID, questionID string) {
	t.Helper()
	dbfx.Exec(t, "UPDATE issue SET status='in_progress' WHERE id=$1", issueID)
	row, err := testHandler.Queries.GetComment(t.Context(), parseUUID(questionID))
	if err != nil {
		t.Fatal(err)
	}
	if row.QuestionAnsweredAt.Valid || row.QuestionAnswerCommentID.Valid || questionClosedByIssue(row) {
		t.Fatal("reopening the issue must restore its system-closed question")
	}
}
