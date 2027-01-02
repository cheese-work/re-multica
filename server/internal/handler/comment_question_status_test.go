package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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

// archiveAgentOnAnswer archives the asking agent in the same statement that
// saves the answer to questionID, as if it lost its runtime a moment after the
// answer was accepted, so the agent cannot start.
func archiveAgentOnAnswer(t *testing.T, questionID, agentID string) {
	t.Helper()
	ctx := context.Background()
	if err := testutil.ExecDDL(ctx, testPool, fmt.Sprintf(`
		CREATE OR REPLACE FUNCTION archive_agent_q345() RETURNS trigger AS $f$
		BEGIN
			IF NEW.parent_id = '%s' THEN UPDATE agent SET archived_at = now() WHERE id = '%s'; END IF;
			RETURN NEW;
		END $f$ LANGUAGE plpgsql;
		DROP TRIGGER IF EXISTS archive_agent_q345 ON comment;
		CREATE TRIGGER archive_agent_q345 AFTER INSERT ON comment FOR EACH ROW EXECUTE FUNCTION archive_agent_q345()`, questionID, agentID)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropArchiveAgentTrigger)
}

func dropArchiveAgentTrigger() {
	_ = testutil.ExecDDL(context.Background(), testPool, `
		DROP TRIGGER IF EXISTS archive_agent_q345 ON comment;
		DROP FUNCTION IF EXISTS archive_agent_q345()`)
}

// The asking agent cannot start: the answer is withdrawn, the question opens
// again and the issue waits in cheese_decision again. The withdrawal bumps the
// issue's revision itself, which must not count as someone else's change.
func TestFailedStartParksTheIssueAgain(t *testing.T) {
	defineCheeseDecision(t)
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
	dbfx.Exec(t, `UPDATE issue SET status = 'blocked' WHERE id = $1`, f.issueID)
	question := askExportQuestion(t, f)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
	archiveAgentOnAnswer(t, question.ID, f.agentID)

	answerExportQuestion(t, question.ID).Want(http.StatusServiceUnavailable)
	if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
		t.Fatalf("the question is open again, issue is %q", got)
	}
	var answered bool
	dbfx.QueryRow(t, `SELECT question_answered_at IS NOT NULL FROM comment WHERE id = $1`, question.ID).Scan(&answered)
	if answered {
		t.Fatal("the withdrawn answer must reopen the question")
	}

	// The card is still answerable once the agent is back.
	dropArchiveAgentTrigger()
	dbfx.Exec(t, `UPDATE agent SET archived_at = NULL WHERE id = $1`, f.agentID)
	answerExportQuestion(t, question.ID).Want(http.StatusCreated)
	if got := issueStatusOf(t, f.issueID); got != "blocked" {
		t.Fatalf("after the retry the issue is %q, want blocked", got)
	}
}

// The withdrawal re-parks only an issue nobody changed since the answer
// restored it; a person's cancel, move or edit stands.
func TestWithdrawalKeepsAChangeMadeAfterTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change string
		want   string
	}{
		{"untouched", ``, "cheese_decision"},
		{"cancelled", `UPDATE issue SET status = 'cancelled', revision = revision + 1 WHERE id = $1`, "cancelled"},
		{"moved to review", `UPDATE issue SET status = 'in_review', revision = revision + 1 WHERE id = $1`, "in_review"},
		{"edited", `UPDATE issue SET revision = revision + 1 WHERE id = $1`, "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defineCheeseDecision(t)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
			dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
			question := askExportQuestion(t, f)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
			var answered AnswerCommentQuestionResponse
			answerExportQuestion(t, question.ID).Want(http.StatusCreated).JSON(&answered)
			ctx := context.Background()
			restored, err := testHandler.Queries.GetIssue(ctx, parseUUID(f.issueID))
			if err != nil || restored.Status != "in_progress" {
				t.Fatalf("restored issue %q, %v", restored.Status, err)
			}
			// No run took the answer, as when the start failed.
			dbfx.Exec(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
			if tc.change != "" {
				dbfx.Exec(t, tc.change, f.issueID)
			}

			var again parkedAgain
			answer := db.Comment{ID: parseUUID(answered.Answer.ID)}
			if _, err := testHandler.withdrawQuestionAnswer(ctx, restored, questionAgent(t, f.agentID), answer, reparkGuard(ctx, restored, &again)); err != nil {
				t.Fatalf("withdraw: %v", err)
			}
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

// Dismissing the last open question releases the issue like an answer does:
// nobody can answer a closed card, so the issue must not stay parked for it.
func TestDismissedQuestionLeavesCheeseDecision(t *testing.T) {
	defineCheeseDecision(t)
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
	dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
	first := askExportQuestion(t, f)
	second := askExportQuestion(t, f)

	dismissQuestion(t, first.ID).Want(http.StatusOK)
	if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
		t.Fatalf("one open question is left, issue is %q", got)
	}
	dismissQuestion(t, second.ID).Want(http.StatusOK)
	if got := issueStatusOf(t, f.issueID); got != "in_progress" {
		t.Fatalf("every question is closed, issue is %q", got)
	}
}

func deleteQuestionComment(t *testing.T, commentID string) {
	t.Helper()
	req := newRequest(http.MethodDelete, "/api/comments/"+commentID, nil)
	testutil.Call(t, testHandler.DeleteComment, withURLParam(req, "commentId", commentID)).Want(http.StatusNoContent)
}

// Dismissing or deleting the last open question starts no agent, so the issue
// goes back to the status the card recorded, todo and backlog included. While
// another question is open it keeps waiting.
func TestClosingAQuestionWithoutAnAnswerRestoresTheRecordedStatus(t *testing.T) {
	closers := []struct {
		name  string
		close func(t *testing.T, issueID, questionID string)
	}{
		{"dismiss", func(t *testing.T, _, questionID string) {
			dismissQuestion(t, questionID).Want(http.StatusOK)
		}},
		{"delete", func(t *testing.T, _, questionID string) {
			deleteQuestionComment(t, questionID)
		}},
		// A question with a reply stays behind as a tombstone.
		{"delete with reply", func(t *testing.T, issueID, questionID string) {
			dbfx.Comment(t, issueID, "let us talk first", testutil.Cols{"parent_id": questionID})
			deleteQuestionComment(t, questionID)
		}},
	}
	for _, closer := range closers {
		for _, prior := range []string{"todo", "backlog", "in_progress", "blocked"} {
			t.Run(closer.name+" from "+prior, func(t *testing.T) {
				defineCheeseDecision(t)
				f := newSupplementFixture(t, "claude", "running", false)
				dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
				dbfx.Exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, f.issueID, prior)
				first := askExportQuestion(t, f)
				second := askExportQuestion(t, f)
				dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)

				closer.close(t, f.issueID, first.ID)
				if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
					t.Fatalf("one open question is left, issue is %q", got)
				}
				closer.close(t, f.issueID, second.ID)
				if got := issueStatusOf(t, f.issueID); got != prior {
					t.Fatalf("every question is closed, issue is %q, want %q", got, prior)
				}
				if n := questionTaskCount(t, f.issueID, f.agentID); n != 0 {
					t.Fatalf("no agent may start, got %d runs", n)
				}
			})
		}
	}
}

// Deleting a question that was already closed releases nothing: a person who
// put the issue in cheese_decision since then keeps it there.
func TestDeletingAClosedQuestionLeavesTheStatus(t *testing.T) {
	defineCheeseDecision(t)
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
	dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
	question := askExportQuestion(t, f)
	dismissQuestion(t, question.ID).Want(http.StatusOK)
	dbfx.Exec(t, `UPDATE issue SET status = 'cheese_decision' WHERE id = $1`, f.issueID)

	deleteQuestionComment(t, question.ID)
	if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
		t.Fatalf("deleting a closed question moved the issue to %q", got)
	}
}

// Deleting an answer opens its question again, so the issue must wait for it
// again. A status set since the question closed stands (RC-424).
func TestDeletingAnAnswerParksTheIssueAgain(t *testing.T) {
	for _, tc := range []struct{ name, prior, change, want string }{
		{"untouched", "blocked", "", "cheese_decision"},
		{"untouched after todo", "todo", "", "cheese_decision"},
		{"moved to review", "blocked", "in_review", "in_review"},
		{"started by hand", "blocked", "in_progress", "in_progress"},
		{"done", "in_progress", "done", "done"},
		// The dismissal restored todo, so in_progress was set by hand.
		{"started by hand after todo", "todo", "in_progress", "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defineCheeseDecision(t)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
			dbfx.Exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, f.issueID, tc.prior)
			first := askExportQuestion(t, f)
			second := askExportQuestion(t, f)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)

			var answered AnswerCommentQuestionResponse
			answerExportQuestion(t, first.ID).Want(http.StatusCreated).JSON(&answered)
			dismissQuestion(t, second.ID).Want(http.StatusOK)
			if got := issueStatusOf(t, f.issueID); got != tc.prior {
				t.Fatalf("every question is closed, issue is %q, want %q", got, tc.prior)
			}
			if tc.change != "" {
				dbfx.Exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, f.issueID, tc.change)
			}

			deleteQuestionComment(t, answered.Answer.ID)
			if got := issueStatusOf(t, f.issueID); got != tc.want {
				t.Fatalf("after the answer is deleted the issue is %q, want %q", got, tc.want)
			}
		})
	}
}

// The answer to the only question moved a todo issue to in_progress, so a todo
// set afterwards is a person's choice and stands (RC-424).
func TestDeletingTheOnlyAnswerKeepsAStatusSetByHand(t *testing.T) {
	defineCheeseDecision(t)
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
	dbfx.Exec(t, `UPDATE issue SET status = 'todo' WHERE id = $1`, f.issueID)
	question := askExportQuestion(t, f)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
	answer := func() string {
		var out AnswerCommentQuestionResponse
		answerExportQuestion(t, question.ID).Want(http.StatusCreated).JSON(&out)
		return out.Answer.ID
	}
	setStatus := func(status string) {
		dbfx.Exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, f.issueID, status)
	}
	wantStatus := func(when, want string) {
		t.Helper()
		if got := issueStatusOf(t, f.issueID); got != want {
			t.Fatalf("%s: issue is %q, want %q", when, got, want)
		}
	}

	first := answer()
	wantStatus("answered", "in_progress")
	setStatus("todo")
	deleteQuestionComment(t, first)
	wantStatus("answer deleted after a manual todo", "todo")

	// An answer that restored nothing must not reuse an earlier restore.
	second := answer()
	setStatus("in_progress")
	deleteQuestionComment(t, second)
	wantStatus("answer that moved nothing deleted", "in_progress")
}

func TestPreviewRejectionSurvivesOtherQuestionClosures(t *testing.T) {
	defineCheeseDecision(t)
	for _, action := range []string{"answer", "dismiss", "delete"} {
		t.Run(action, func(t *testing.T) {
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)
			dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
			preview := exportQuestionBody(f.triggerID)
			preview["question"].(map[string]any)["decision_kind"] = "gate2_preview"
			preview["question"].(map[string]any)["concept_decision_url"] = "https://example.test/issues/design#owner"
			addNewPageComparison(t, preview, f.issueID, f.agentID)
			card := postAgentComment(t, f.issueID, f.agentID, f.taskID, preview)
			concept := exportQuestionBody(f.triggerID)
			concept["question"].(map[string]any)["decision_kind"] = "gate1_design"
			older := postAgentComment(t, f.issueID, f.agentID, f.taskID, concept)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
			answerQuestion(t, card.ID, []map[string]any{{"question_id": "scope", "option_ids": []string{"wrong_concept"}}}).Want(http.StatusCreated)

			switch action {
			case "answer":
				answerExportQuestion(t, older.ID).Want(http.StatusCreated)
			case "dismiss":
				dismissQuestion(t, older.ID).Want(http.StatusOK)
			case "delete":
				req := newRequest(http.MethodDelete, "/api/comments/"+older.ID, nil)
				testutil.Call(t, testHandler.DeleteComment, withURLParam(req, "commentId", older.ID)).Want(http.StatusNoContent)
			}
			if got := issueStatusOf(t, f.issueID); got != cheeseDecisionStatus {
				t.Errorf("after %s of an older card, status = %q, want %q", action, got, cheeseDecisionStatus)
			}

			newer := postAgentComment(t, f.issueID, f.agentID, f.taskID, concept)
			dismissQuestion(t, newer.ID).Want(http.StatusOK)
			if got := issueStatusOf(t, f.issueID); got != cheeseDecisionStatus {
				t.Errorf("after dismissing the new concept card, status = %q, want %q", got, cheeseDecisionStatus)
			}
			newer = postAgentComment(t, f.issueID, f.agentID, f.taskID, concept)
			answerExportQuestion(t, newer.ID).Want(http.StatusCreated)
			if got := issueStatusOf(t, f.issueID); got != "in_progress" {
				t.Errorf("after answering the new concept card, status = %q, want in_progress", got)
			}
		})
	}
}
