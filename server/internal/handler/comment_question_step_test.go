package handler

import (
	"fmt"
	"github.com/multica-ai/multica/server/internal/testutil"
	"net/http"
	"testing"
)

func TestQuestionHoldsStep(t *testing.T) {
	for _, order := range []string{"step first", "blocking first"} {
		t.Run(order, func(t *testing.T) {
			defineCheeseDecision(t)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", f.issueID)
			dbfx.Exec(t, "UPDATE issue SET status='in_progress' WHERE id=$1", f.issueID)
			body := exportQuestionBody(f.triggerID)
			body["question"].(map[string]any)["holds_step"] = "preview"
			step := postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
			if got := issueStatusOf(t, f.issueID); got != "in_progress" {
				t.Fatalf("step parked issue: %s", got)
			}
			var prior string
			dbfx.QueryRow(t, "SELECT coalesce(question->>'prior_status','') FROM comment WHERE id=$1", step.ID).Scan(&prior)
			if prior != "" {
				t.Fatal("step recorded prior status")
			}
			blocking := askExportQuestion(t, f)
			dismiss := func(id string) {
				req := newRequest(http.MethodPost, "/api/comments/"+id+"/question/dismiss?workspace_id="+testWorkspaceID, nil)
				testutil.Call(t, testHandler.DismissCommentQuestion, withURLParam(req, "commentId", id)).Want(http.StatusOK)
			}
			if order == "step first" {
				dismiss(step.ID)
				if issueStatusOf(t, f.issueID) != "cheese_decision" {
					t.Fatal("step released blocking card")
				}
				dismiss(blocking.ID)
			} else {
				dismiss(blocking.ID)
				if issueStatusOf(t, f.issueID) != "in_progress" {
					t.Fatal("step prevented release")
				}
				dismiss(step.ID)
			}
			if issueStatusOf(t, f.issueID) != "in_progress" {
				t.Fatal("wrong final status")
			}
			var released string
			dbfx.QueryRow(t, "SELECT coalesce(question->>'released_status','') FROM comment WHERE id=$1", step.ID).Scan(&released)
			if released != "" {
				t.Fatal("step recorded released status")
			}
		})
	}
}

func TestQuestionStepAnswer(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprint(manual), func(t *testing.T) {
			defineCheeseDecision(t)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", f.issueID)
			dbfx.Exec(t, "UPDATE issue SET status='in_progress' WHERE id=$1", f.issueID)
			body := exportQuestionBody(f.triggerID)
			body["question"].(map[string]any)["holds_step"] = "preview"
			step := postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
			if manual {
				dbfx.Exec(t, "UPDATE issue SET status='cheese_decision' WHERE id=$1", f.issueID)
			}
			dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed',completed_at=now() WHERE id=$1", f.taskID)
			answerExportQuestion(t, step.ID).Want(http.StatusCreated)
			want := "in_progress"
			if manual {
				want = "cheese_decision"
			}
			if got := issueStatusOf(t, f.issueID); got != want {
				t.Fatalf("status=%s want %s", got, want)
			}
			var recorded bool
			dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM comment WHERE id=$1 AND question ? 'released_status')", step.ID).Scan(&recorded)
			if recorded {
				t.Fatal("step answer recorded released_status")
			}
		})
	}
}

func TestQuestionStepClosingPreservesUnrelatedWait(t *testing.T) {
	for _, action := range []string{"answer", "dismiss", "delete"} {
		t.Run(action, func(t *testing.T) {
			defineCheeseDecision(t)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", f.issueID)
			dbfx.Exec(t, "UPDATE issue SET status='in_progress' WHERE id=$1", f.issueID)
			body := exportQuestionBody(f.triggerID)
			body["question"].(map[string]any)["holds_step"] = "preview"
			step := postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
			dbfx.Exec(t, "UPDATE issue SET status='cheese_decision' WHERE id=$1", f.issueID)
			switch action {
			case "answer":
				dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed',completed_at=now() WHERE id=$1", f.taskID)
				answerExportQuestion(t, step.ID).Want(http.StatusCreated)
			case "dismiss":
				req := newRequest(http.MethodPost, "/api/comments/"+step.ID+"/question/dismiss?workspace_id="+testWorkspaceID, nil)
				testutil.Call(t, testHandler.DismissCommentQuestion, withURLParam(req, "commentId", step.ID)).Want(http.StatusOK)
			case "delete":
				req := newRequest(http.MethodDelete, "/api/comments/"+step.ID+"?workspace_id="+testWorkspaceID, nil)
				testutil.Call(t, testHandler.DeleteComment, withURLParam(req, "commentId", step.ID)).Want(http.StatusNoContent)
			}
			if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
				t.Fatalf("%s released unrelated wait: %s", action, got)
			}
			var recorded bool
			dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM comment WHERE id=$1 AND question ? 'released_status')", step.ID).Scan(&recorded)
			if recorded {
				t.Fatal("scoped card acquired release bookkeeping")
			}
		})
	}
}
