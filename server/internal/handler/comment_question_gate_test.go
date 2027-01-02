package handler

import (
	"context"
	"encoding/json"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestQuestionEvidenceGate(t *testing.T) {
	for _, tc := range []struct {
		name, kind, code string
		enabled, proof   bool
	}{
		{"step missing kind", "", "decision_kind_required", true, false},
		{"step preview", "gate2_preview", "preview_proof_required", true, false},
		{"step off", "", "", false, false},
		{"missing kind", "", "decision_kind_required", true, false},
		{"missing preview", "gate2_preview", "preview_proof_required", true, false},
		{"same agent", "gate2_preview", "preview_proof_required", true, true},
		{"stale preview", "gate2_preview", "preview_proof_required", true, true},
		{"attachment refusal", "", "decision_kind_required", true, false},
		{"invalid kind", "unknown", "invalid", true, false},
		{"already waiting", "", "", true, false},
		{"valid preview", "gate2_preview", "", true, true},
		{"design", "gate1_design", "", true, false},
		{"risk", "risk", "", true, false},
		{"off missing kind", "", "", false, false},
		{"off missing preview", "gate2_preview", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defineCheeseDecision(t)
			setTransitionGateForTest(t, map[string]any{"enabled": tc.enabled})
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Exec(t, "UPDATE issue SET status = 'in_progress' WHERE id = $1", f.issueID)
			linkCandidatePRForTest(t, f.issueID, "open", gateTestHead, "SUCCESS")
			if tc.proof {
				recordGatePreviewForTest(t, f.issueID)
			}
			if tc.name == "same agent" {
				dbfx.Exec(t, "UPDATE preview_proof SET writer_id=$2 WHERE issue_id=$1", f.issueID, f.agentID)
			}
			if tc.name == "stale preview" {
				dbfx.Exec(t, "UPDATE preview_proof SET head_sha='old' WHERE issue_id=$1", f.issueID)
			}
			if tc.name == "already waiting" {
				dbfx.Exec(t, "UPDATE issue SET status='cheese_decision' WHERE id=$1", f.issueID)
			}
			body := exportQuestionBody(f.triggerID)
			body["question"].(map[string]any)["decision_kind"] = tc.kind
			if tc.kind == "gate2_preview" {
				body["question"].(map[string]any)["concept_decision_url"] = "https://example.test/issues/design"
				addNewPageComparison(t, body, f.issueID, f.agentID)
			}
			if strings.HasPrefix(tc.name, "step ") {
				body["question"].(map[string]any)["holds_step"] = "preview"
			}
			if tc.name == "attachment refusal" {
				body["attachment_ids"] = []string{proofAttachmentForTest(t, f.issueID, "video/webm")}
			}
			revision := issueRevisionForTest(t, f.issueID)
			counts := func() []int {
				return []int{
					dbfx.Count(t, "SELECT count(*) FROM comment WHERE issue_id=$1", f.issueID),
					dbfx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", f.issueID),
					dbfx.Count(t, "SELECT count(*) FROM issue_wakeup WHERE issue_id=$1", f.issueID),
				}
			}
			before := counts()
			req := agentRequest(http.MethodPost, "/api/issues/"+f.issueID+"/comments", body, f.agentID, f.taskID)
			resp := testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID))
			if tc.code != "" {
				if tc.code == "invalid" {
					resp.Want(http.StatusBadRequest)
				} else {
					wantGateRefusal(t, resp, tc.code)
				}
				if issueStatusOf(t, f.issueID) != "in_progress" || issueRevisionForTest(t, f.issueID) != revision {
					t.Fatal("refusal mutated issue")
				}
				for i, n := range counts() {
					if n != before[i] {
						t.Fatal("refusal left side effects")
					}
				}
			} else {
				resp.Want(http.StatusCreated)
				want := "cheese_decision"
				if tc.name == "step off" {
					want = "in_progress"
				}
				if issueStatusOf(t, f.issueID) != want {
					t.Fatal("card did not park issue")
				}
			}
		})
	}
}

// Reopening a card must remain possible after proof expires, without bypassing
// the status gate. Test both answer deletion and failed-resume withdrawal.
func TestQuestionEvidenceRepark(t *testing.T) {
	for _, path := range []string{"delete", "failed resume", "legacy"} {
		for _, valid := range []bool{false, true} {
			t.Run(path+map[bool]string{true: " valid", false: " stale"}[valid], func(t *testing.T) {
				defineCheeseDecision(t)
				f := newSupplementFixture(t, "claude", "running", false)
				dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", f.issueID)
				dbfx.Exec(t, "UPDATE issue SET status='in_progress' WHERE id=$1", f.issueID)
				linkCandidatePRForTest(t, f.issueID, "open", gateTestHead, "SUCCESS")
				recordGatePreviewForTest(t, f.issueID)
				body := exportQuestionBody(f.triggerID)
				body["question"].(map[string]any)["decision_kind"] = "gate2_preview"
				body["question"].(map[string]any)["concept_decision_url"] = "https://example.test/issues/design"
				addNewPageComparison(t, body, f.issueID, f.agentID)
				question := postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
				dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1", f.taskID)
				var answer AnswerCommentQuestionResponse
				answerExportQuestion(t, question.ID).Want(http.StatusCreated).JSON(&answer)
				ctx := context.Background()
				restored, err := testHandler.Queries.GetIssue(ctx, parseUUID(f.issueID))
				if err != nil {
					t.Fatal(err)
				}
				dbfx.Exec(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", f.issueID)
				gateOn(t)
				if path == "legacy" {
					dbfx.Exec(t, "UPDATE comment SET question=question - 'decision_kind' WHERE id=$1", question.ID)
				}
				if !valid {
					dbfx.Exec(t, "UPDATE preview_proof SET head_sha='old' WHERE issue_id=$1", f.issueID)
				}
				if path == "delete" {
					req := newRequest(http.MethodDelete, "/api/comments/"+answer.Answer.ID+"?workspace_id="+testWorkspaceID, nil)
					testutil.Call(t, testHandler.DeleteComment, withURLParam(req, "commentId", answer.Answer.ID)).Want(http.StatusNoContent)
				} else {
					var again parkedAgain
					_, err := testHandler.withdrawQuestionAnswer(ctx, restored, questionAgent(t, f.agentID), db.Comment{ID: parseUUID(answer.Answer.ID)}, reparkGuard(ctx, restored, &again))
					if err != nil {
						t.Fatal(err)
					}
				}
				want := "in_progress"
				if valid && path != "legacy" {
					want = "cheese_decision"
				}
				if got := issueStatusOf(t, f.issueID); got != want {
					t.Fatalf("status=%s want %s", got, want)
				}
				var answered bool
				dbfx.QueryRow(t, "SELECT question_answered_at IS NOT NULL FROM comment WHERE id=$1", question.ID).Scan(&answered)
				if answered {
					t.Fatal("card was trapped closed")
				}
				// A reopened card can still be dismissed even with stale preview proof.
				req := newRequest(http.MethodPost, "/api/comments/"+question.ID+"/question/dismiss?workspace_id="+testWorkspaceID, nil)
				testutil.Call(t, testHandler.DismissCommentQuestion, withURLParam(req, "commentId", question.ID)).Want(http.StatusOK)
				var stored []byte
				dbfx.QueryRow(t, "SELECT question FROM comment WHERE id=$1", question.ID).Scan(&stored)
				var payload map[string]any
				_ = json.Unmarshal(stored, &payload)
				if path != "legacy" && payload["decision_kind"] != "gate2_preview" {
					t.Fatal("stored kind lost")
				}
			})
		}
	}
}
