package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// defineCheeseDecision defines the workspace's cheese_decision status for the
// test and removes it afterwards.
func defineCheeseDecision(t *testing.T) {
	t.Helper()
	dbfx.Exec(t, `
		INSERT INTO issue_status (workspace_id, key, name, description, category, color, position)
		VALUES ($1, 'cheese_decision', 'Cheese Decision', '', 'started', '#888888', 60)
		ON CONFLICT DO NOTHING`, testWorkspaceID)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue_status WHERE workspace_id = $1 AND key = 'cheese_decision'`, testWorkspaceID)
	})
}

func askExportQuestion(t *testing.T, f supplementFixture) CommentResponse {
	t.Helper()
	return postAgentComment(t, f.issueID, f.agentID, f.taskID, exportQuestionBody(f.triggerID))
}

func answerExportQuestion(t *testing.T, questionID string) *testutil.Response {
	t.Helper()
	return answerQuestion(t, questionID, []map[string]any{{"question_id": "scope", "option_ids": []string{"filtered"}}})
}

// RC-345: a question card moves the issue to cheese_decision in the comment's
// own transaction, and the answer moves it back and starts the asking agent.
func TestAgentQuestionRoundTripsThroughCheeseDecision(t *testing.T) {
	for _, tc := range []struct{ prior, restored string }{
		{"in_progress", "in_progress"},
		{"todo", "in_progress"},
		{"backlog", "in_progress"},
		{"blocked", "blocked"},
	} {
		t.Run(tc.prior, func(t *testing.T) {
			defineCheeseDecision(t)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
			dbfx.Exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, f.issueID, tc.prior)

			question := askExportQuestion(t, f)
			if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
				t.Fatalf("after the question the issue is %q, want cheese_decision", got)
			}
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)

			answerExportQuestion(t, question.ID).Want(http.StatusCreated)
			if got := issueStatusOf(t, f.issueID); got != tc.restored {
				t.Fatalf("after the answer the issue is %q, want %q", got, tc.restored)
			}
			if n := questionTaskCount(t, f.issueID, f.agentID); n != 1 {
				t.Fatalf("the answer must still start the asking agent, got %d runs", n)
			}
		})
	}
}

// A workspace without the status, and an issue that is already closed, keep
// the old behaviour: the question and the answer work and the status stays.
func TestAgentQuestionLeavesStatusAloneWithoutCheeseDecision(t *testing.T) {
	t.Run("status not defined", func(t *testing.T) {
		f := newSupplementFixture(t, "claude", "running", false)
		dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
		dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
		question := askExportQuestion(t, f)
		dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
		answerExportQuestion(t, question.ID).Want(http.StatusCreated)
		if got := issueStatusOf(t, f.issueID); got != "in_progress" {
			t.Fatalf("issue is %q, want in_progress", got)
		}
	})
	t.Run("issue already closed", func(t *testing.T) {
		defineCheeseDecision(t)
		f := newSupplementFixture(t, "claude", "running", false)
		dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
		dbfx.Exec(t, `UPDATE issue SET status = 'cancelled' WHERE id = $1`, f.issueID)
		askExportQuestion(t, f)
		if got := issueStatusOf(t, f.issueID); got != "cancelled" {
			t.Fatalf("a closed issue moved to %q", got)
		}
	})
}

// Re-answering, plain comments, a person who moved the issue on, and a second
// open question must not corrupt the status.
func TestAgentQuestionStatusSurvivesOtherWrites(t *testing.T) {
	defineCheeseDecision(t)
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
	dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
	first := askExportQuestion(t, f)
	second := askExportQuestion(t, f)
	postAgentComment(t, f.issueID, f.agentID, f.taskID, map[string]any{"content": "just a note", "parent_id": f.triggerID})
	if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
		t.Fatalf("a second question or a plain comment moved the issue to %q", got)
	}
	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)

	answerExportQuestion(t, first.ID).Want(http.StatusCreated)
	if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
		t.Fatalf("one open question is left, issue is %q", got)
	}
	answerExportQuestion(t, first.ID).Want(http.StatusConflict)
	if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
		t.Fatalf("a re-answer moved the issue to %q", got)
	}
	answerExportQuestion(t, second.ID).Want(http.StatusCreated)
	if got := issueStatusOf(t, f.issueID); got != "in_progress" {
		t.Fatalf("every question is answered, issue is %q", got)
	}

	third := askExportQuestion(t, f)
	dbfx.Exec(t, `UPDATE issue SET status = 'in_review' WHERE id = $1`, f.issueID)
	answerExportQuestion(t, third.ID).Want(http.StatusCreated)
	if got := issueStatusOf(t, f.issueID); got != "in_review" {
		t.Fatalf("an answer overwrote a status someone else set: %q", got)
	}
}

// A person cancels the issue while the question's transaction waits for the
// issue row: the question is saved and the cancellation stands. The decision
// to park is made on the locked row, not on the read that came before.
func TestAgentQuestionDoesNotReviveAnIssueCancelledMeanwhile(t *testing.T) {
	defineCheeseDecision(t)
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
	dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)

	ctx := context.Background()
	cancelTx, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelTx.Rollback(ctx)
	// The cancellation holds the issue row, uncommitted.
	if _, err := cancelTx.Exec(ctx, `UPDATE issue SET status = 'cancelled' WHERE id = $1`, f.issueID); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := agentRequest(http.MethodPost, "/api/issues/"+f.issueID+"/comments", exportQuestionBody(f.triggerID), f.agentID, f.taskID)
		testHandler.CreateComment(rec, withURLParam(req, "id", f.issueID))
	}()
	// The question has read the issue as in_progress and now waits for the lock.
	deadline := time.Now().Add(10 * time.Second)
	for dbfx.Count(t, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the question never waited for the issue row")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cancelTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if rec.Code != http.StatusCreated {
		t.Fatalf("question status %d: %s", rec.Code, rec.Body.String())
	}
	if got := issueStatusOf(t, f.issueID); got != "cancelled" {
		t.Fatalf("the question revived a cancelled issue: %q", got)
	}
}

// When the answer's agent cannot start, the answer is withdrawn and the issue
// waits again, but only if nobody moved it since the answer restored it.
func TestParkIssueAgainKeepsADecisionMadeMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change string
		want   string
	}{
		{"untouched", ``, "cheese_decision"},
		{"cancelled", `UPDATE issue SET status = 'cancelled' WHERE id = $1`, "cancelled"},
		{"moved to review", `UPDATE issue SET status = 'in_review' WHERE id = $1`, "in_review"},
		{"changed since", `UPDATE issue SET revision = revision + 1 WHERE id = $1`, "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defineCheeseDecision(t)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
			dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
			question := askExportQuestion(t, f)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
			answerExportQuestion(t, question.ID).Want(http.StatusCreated)
			restored, err := testHandler.Queries.GetIssue(context.Background(), parseUUID(f.issueID))
			if err != nil || restored.Status != "in_progress" {
				t.Fatalf("restored issue %q, %v", restored.Status, err)
			}
			// The withdrawal reopened the question.
			dbfx.Exec(t, `UPDATE comment SET question_answered_at = NULL, question_answer_comment_id = NULL WHERE id = $1`, question.ID)
			if tc.change != "" {
				dbfx.Exec(t, tc.change, f.issueID)
			}

			req := newRequest(http.MethodPost, "/api/comments/"+question.ID+"/question-answer", nil)
			testHandler.parkIssueAgain(context.Background(), req, restored, "member", testUserID)
			if got := issueStatusOf(t, f.issueID); got != tc.want {
				t.Fatalf("issue is %q, want %q", got, tc.want)
			}
		})
	}
}

// Two cards on a blocked issue: whichever is answered last, the issue goes
// back to blocked, not to in_progress.
func TestTwoQuestionsRestoreTheOriginalStatusInEitherOrder(t *testing.T) {
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		t.Run(fmt.Sprintf("answer %d then %d", order[0], order[1]), func(t *testing.T) {
			defineCheeseDecision(t)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
			dbfx.Exec(t, `UPDATE issue SET status = 'blocked' WHERE id = $1`, f.issueID)
			cards := []CommentResponse{askExportQuestion(t, f), askExportQuestion(t, f)}
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)

			answerExportQuestion(t, cards[order[0]].ID).Want(http.StatusCreated)
			if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
				t.Fatalf("one card is open, issue is %q", got)
			}
			answerExportQuestion(t, cards[order[1]].ID).Want(http.StatusCreated)
			if got := issueStatusOf(t, f.issueID); got != "blocked" {
				t.Fatalf("both answered, issue is %q, want blocked", got)
			}
		})
	}
}
