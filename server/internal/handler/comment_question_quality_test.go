package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestCreateCommentQuestionQuality(t *testing.T) {
	defineCheeseDecision(t)
	store := &recordingStorage{}
	handler := *testHandler
	handler.Storage = store
	var previous []byte
	if err := testPool.QueryRow(t.Context(), `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE workspace SET settings = $2 WHERE id = $1`, testWorkspaceID, previous)
	})
	const modeSQL = `UPDATE workspace SET settings = jsonb_set(settings, '{ask_guard_mode}', to_jsonb($2::text)) WHERE id = $1`
	for _, tc := range []struct {
		name, gate, mode, media string
		attachments             int
		details                 map[string]string
		missing                 []string
	}{
		{name: "preview with eight images needs weak point", gate: "preview", media: "image/png", attachments: 8, details: map[string]string{"change_summary": "Adds a page control", "weak_point": "  \x00  "}, missing: []string{"weak_point"}},
		{name: "preview with two images and limits", gate: "preview", media: "image/png", attachments: 2, details: map[string]string{"change_summary": "Hiển thị hai bản", "weak_point": "Chỉ áp dụng cho khung đã lưu"}},
		{name: "same preview with no images", gate: "preview", details: map[string]string{"change_summary": "Hiển thị hai bản", "weak_point": "Chỉ áp dụng cho khung đã lưu"}, missing: []string{"image attachment"}},
		{name: "text does not count as an image", gate: "preview", media: "text/plain", attachments: 1, details: map[string]string{"change_summary": "Shows two versions", "weak_point": "Saved frames only"}, missing: []string{"image attachment"}},
		{name: "product needs both explanations for every option", gate: "product", missing: []string{"options[0].description", "options[0].weak_point", "options[1].description", "options[1].weak_point"}},
		{name: "permission needs both risk and alternative", gate: "permissions", details: map[string]string{"permission_need": "Publish the build receipt"}, missing: []string{"permission_risk", "without_permission"}},
		{name: "complete permissions", gate: "permissions", details: map[string]string{"permission_need": "Publish the build receipt", "permission_risk": "Allows more writes", "without_permission": "Publish it by hand"}},
		{name: "complete access", gate: "access", details: map[string]string{"permission_need": "Read the receipt", "permission_risk": "Access to other receipts", "without_permission": "Ask for a copy"}},
		{name: "complete secrets", gate: "secrets", details: map[string]string{"permission_need": "Sign a test build", "permission_risk": "Signer is shared", "without_permission": "Use an unsigned build"}},
		{name: "design requires a recommendation", gate: "design", missing: []string{"recommended=true"}},
		{name: "complete product", gate: "product"},
		{name: "complete design", gate: "design"},
		{name: "warning leaves old card answerable", gate: "product", mode: "warn"},
		{name: "off accepts incomplete card", gate: "preview", mode: "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode := tc.mode
			if mode == "" {
				mode = "block"
			}
			dbfx.Exec(t, modeSQL, testWorkspaceID, mode)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere(`issue_id = $1`), f.issueID)
			body := exportQuestionBody(f.triggerID)
			q := body["question"].(map[string]any)
			q["gate"], q["details"] = tc.gate, tc.details
			if tc.gate == "preview" {
				q["concept_decision_url"] = "https://example.test/issues/design"
			}
			if (tc.gate == "product" || tc.gate == "design") && tc.mode == "" && (len(tc.missing) == 0 || tc.name == "design requires a recommendation") {
				options := q["questions"].([]map[string]any)[0]["options"].([]map[string]any)
				for _, option := range options {
					option["description"], option["weak_point"] = "Works in the current view", "Only one export at a time"
				}
				if len(tc.missing) > 0 {
					delete(options[0], "recommended")
				}
			}
			var attachments []string
			for i := range tc.attachments {
				attachments = append(attachments, dbfx.Insert(t, "attachment", testutil.Cols{
					"workspace_id": testWorkspaceID, "uploader_type": "agent", "uploader_id": f.agentID,
					"filename": fmt.Sprintf("preview-%d.png", i), "url": "https://example.test/preview", "width": 1440,
					"content_type": tc.media, "size_bytes": 1,
				}))
			}
			body["attachment_ids"] = attachments
			if tc.gate == "preview" {
				q["ui_comparison"] = map[string]any{"route": "/new-page", "role": "owner", "width": 1440, "new_page": true, "draft_screenshot": "preview-0.png"}
				if mode == "off" {
					addNewPageComparison(t, body, f.issueID, f.agentID)
				}
			}
			before, err := testHandler.Queries.GetIssue(t.Context(), parseUUID(f.issueID))
			if err != nil {
				t.Fatal(err)
			}
			req := agentRequest(http.MethodPost, "/api/issues/"+f.issueID+"/comments", body, f.agentID, f.taskID)
			res := testutil.Call(t, handler.CreateComment, withURLParam(req, "id", f.issueID))
			if len(tc.missing) == 0 {
				var card CommentResponse
				res.Want(http.StatusCreated).JSON(&card)
				for key, value := range tc.details {
					if !strings.Contains(string(card.Question), key) || !strings.Contains(string(card.Question), value) {
						t.Fatalf("missing persisted %s in %s", key, card.Question)
					}
				}
				if mode == "warn" {
					dbfx.Exec(t, modeSQL, testWorkspaceID, "block")
					dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
					answerQuestion(t, card.ID, []map[string]any{{"question_id": "scope", "option_ids": []string{"filtered"}}}).Want(http.StatusCreated)
				}
				return
			}
			res.Want(http.StatusUnprocessableEntity)
			for _, field := range tc.missing {
				if !strings.Contains(res.Body.String(), field) {
					t.Errorf("missing %q in %s", field, res.Body)
				}
			}
			after, err := testHandler.Queries.GetIssue(t.Context(), parseUUID(f.issueID))
			if err != nil || after.Status != before.Status || after.Revision != before.Revision {
				t.Fatalf("refusal changed issue status or revision: %v", err)
			}
			if n := dbfx.Count(t, `SELECT count(*) FROM comment WHERE issue_id = $1 AND question IS NOT NULL`, f.issueID); n != 0 {
				t.Errorf("refusal left %d cards", n)
			}
			if len(store.deleted) < len(attachments) {
				t.Fatal("refusal did not send discarded files to storage cleanup")
			}
			store.deleted = nil
			for _, id := range attachments {
				if n := dbfx.Count(t, `SELECT count(*) FROM attachment WHERE id = $1`, id); n != 0 {
					t.Errorf("refusal left upload %s", id)
				}
			}
		})
	}
}

func TestPreviewAnswerKeepsScopeAndRoutesWrongConcept(t *testing.T) {
	defineCheeseDecision(t)
	for _, tc := range []struct{ option, status, message string }{
		{"filtered", "in_progress", "Answered the appearance review only"},
		{"wrong_concept", "cheese_decision", "Return the proposal to design"},
	} {
		t.Run(tc.option, func(t *testing.T) {
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere(`issue_id = $1`), f.issueID)
			dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
			body := exportQuestionBody(f.triggerID)
			question := body["question"].(map[string]any)
			question["decision_kind"] = "gate2_preview"
			question["concept_decision_url"] = "https://example.test/issues/design#owner"
			addNewPageComparison(t, body, f.issueID, f.agentID)
			card := postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
			var result AnswerCommentQuestionResponse
			answerQuestion(t, card.ID, []map[string]any{{"question_id": "scope", "option_ids": []string{tc.option}}}).
				Want(http.StatusCreated).JSON(&result)
			var stored agentquestion.AnswerPayload
			if err := json.Unmarshal(result.Answer.QuestionAnswer, &stored); err != nil {
				t.Fatal(err)
			}
			if !result.AgentStarted || stored.DecisionScope != "appearance" || !strings.Contains(result.Answer.Content, tc.message) {
				t.Fatalf("unexpected answer receipt: %+v", result)
			}
			if got := issueStatusOf(t, f.issueID); got != tc.status {
				t.Fatalf("issue status = %q, want %q", got, tc.status)
			}
		})
	}
}

func addNewPageComparison(t *testing.T, body map[string]any, issueID, agentID string) {
	t.Helper()
	body["question"].(map[string]any)["ui_comparison"] = map[string]any{
		"route": "/new-page", "role": "owner", "width": 1440, "new_page": true, "draft_screenshot": "draft.png",
	}
	body["attachment_ids"] = []string{dbfx.Insert(t, "attachment", testutil.Cols{
		"workspace_id": testWorkspaceID, "issue_id": issueID, "uploader_type": "agent", "uploader_id": agentID,
		"filename": "draft.png", "url": "https://example.test/draft.png",
		"content_type": "image/png", "size_bytes": 1, "width": 1440,
	})}
}

func TestPreviewWithoutComparisonFromUnrecognizedClient(t *testing.T) {
	defineCheeseDecision(t)
	for _, version := range []string{"", "unknown"} {
		t.Run("version="+version, func(t *testing.T) {
			f := newSupplementFixture(t, "claude", "running", false)
			body := exportQuestionBody(f.triggerID)
			q := body["question"].(map[string]any)
			const decisionURL = "https://example.test/issues/design#owner"
			if version == "" {
				// The older CLI sends its card text as comment content.
				body["content"] = "Review this preview.\n\nConcept decision: " + decisionURL
			} else {
				q["concept_decision_url"] = decisionURL
			}
			dbfx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID)
			q["decision_kind"] = "gate2_preview"
			req := agentRequest(http.MethodPost, "/api/issues/"+f.issueID+"/comments", body, f.agentID, f.taskID)
			if version != "" {
				req.Header.Set(agentquestion.UIComparisonHeader, version)
			}
			var card CommentResponse
			testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID)).Want(http.StatusCreated).JSON(&card)
			var question agentquestion.Payload
			if err := json.Unmarshal(card.Question, &question); err != nil || !question.IsPreview() || question.UIComparison != nil || question.ConceptDecisionURL != decisionURL {
				t.Fatalf("stored card must count as a preview with a concept link and no comparison: %s (%v)", card.Question, err)
			}
			options := question.Questions[0].Options
			if option := options[len(options)-1]; option.ID != agentquestion.WrongConceptOptionID || option.Label != "Sai hướng" {
				t.Fatalf("missing the fixed wrong-concept choice: %+v", options)
			}
			dbfx.Cleanup(t, testutil.DeleteTasksWhere(`issue_id = $1`), f.issueID)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
			answerQuestion(t, card.ID, []map[string]any{{"question_id": "scope", "option_ids": []string{agentquestion.WrongConceptOptionID}}}).
				Want(http.StatusCreated)
			if got := issueStatusOf(t, f.issueID); got != cheeseDecisionStatus {
				t.Fatalf("after rejecting the concept, status = %q, want %q", got, cheeseDecisionStatus)
			}
		})
	}
}

func TestStopPreviewEvidenceAtCreate(t *testing.T) {
	defineCheeseDecision(t)
	f := newSupplementFixture(t, "claude", "running", false)
	body := exportQuestionBody(f.triggerID)
	q := body["question"].(map[string]any)
	q["concept_decision_url"] = "https://example.test/issues/design#owner"
	q["decision_kind"] = "gate2_preview"
	post := func() *testutil.Response {
		req := agentRequest(http.MethodPost, "/api/issues/"+f.issueID+"/comments", body, f.agentID, f.taskID)
		req.Header.Set(agentquestion.UIComparisonHeader, agentquestion.UIComparisonVersion)
		return testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID))
	}
	got := post().Want(http.StatusBadRequest).Text()
	if !strings.Contains(got, "ui_comparison.new_page") || !strings.Contains(got, "--attachment") {
		t.Fatalf("missing actionable comparison error: %s", got)
	}
	addNewPageComparison(t, body, f.issueID, f.agentID)
	comparison := q["ui_comparison"].(map[string]any)
	comparison["route"] = "/settings?tab=workspace"
	delete(comparison, "new_page")
	comparison["adds_control"] = true
	comparison["current_page"] = map[string]any{
		"route": comparison["route"], "role": "owner", "width": 1440,
		"commit":     "8cc7b73b9f7273fc6933dbc0de8b209816604976",
		"screenshot": "current.png", "controls": []string{"Reason", "Ends", "Pause"},
	}
	post().Want(http.StatusBadRequest)
	current := dbfx.Insert(t, "attachment", testutil.Cols{
		"workspace_id": testWorkspaceID, "uploader_type": "agent", "uploader_id": f.agentID,
		"filename": "current.png", "url": "https://example.test/current.png",
		"content_type": "image/png", "size_bytes": 1, "width": 1440,
	})
	body["attachment_ids"] = append(body["attachment_ids"].([]string), current)
	var card CommentResponse
	post().Want(http.StatusCreated).JSON(&card)
	for _, expected := range []string{"control_placement", "current.png", "Pause", "8cc7b73b9"} {
		if !strings.Contains(string(card.Question), expected) {
			t.Fatalf("expected %q in the persisted comparison", expected)
		}
	}
	if len(card.Attachments) != 2 {
		t.Fatalf("expected both captures on the card, got %d", len(card.Attachments))
	}
}
