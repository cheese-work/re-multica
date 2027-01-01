package handler

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func TestOwnerDecisionCandidateLog(t *testing.T) {
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)
	dbfx.Cleanup(t, `DELETE FROM owner_decision WHERE issue_id = $1`, f.issueID)
	projectID := uuidToString(dbid.NewV7())
	dbfx.Exec(t, `INSERT INTO project (id, workspace_id, title) VALUES ($1, $2, 'Decision pilot')`, projectID, testWorkspaceID)
	dbfx.Cleanup(t, `DELETE FROM project WHERE id = $1`, projectID)
	dbfx.Exec(t, `UPDATE issue SET project_id = $2 WHERE id = $1`, f.issueID, projectID)
	var settings []byte
	dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&settings)
	dbfx.Cleanup(t, `UPDATE workspace SET settings = $2::jsonb WHERE id = $1`, testWorkspaceID, settings)
	dbfx.Exec(t, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) ||
		jsonb_build_object('owner_decision', jsonb_build_object('owner_user_id', $2::text, 'enabled', true))
		WHERE id = $1`, testWorkspaceID, testUserID)

	askOn := func(f supplementFixture) CommentResponse {
		body := exportQuestionBody(f.triggerID)
		body["question"].(map[string]any)["gate"] = "unclear_request"
		return postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
	}
	ask := func() CommentResponse { return askOn(f) }
	answer := func(question CommentResponse, session bool, wantStatus int) string {
		req := newRequest(http.MethodPost, "/api/comments/"+question.ID+"/question-answer", map[string]any{
			"answers": []map[string]any{{"question_id": "scope", "option_ids": []string{"filtered"}}},
		})
		if session {
			req = req.WithContext(middleware.WithLoginSession(req.Context()))
		} else {
			req = req.WithContext(middleware.WithPersonalAccessToken(req.Context(), middleware.PATAuth{}))
		}
		testutil.Call(t, testHandler.AnswerCommentQuestion, withURLParam(req, "commentId", question.ID)).Want(wantStatus)
		if wantStatus != http.StatusCreated {
			return ""
		}
		var id string
		dbfx.QueryRow(t, `SELECT question_answer_comment_id FROM comment WHERE id = $1`, question.ID).Scan(&id)
		return id
	}

	firstCard := ask()
	first := answer(firstCard, true, http.StatusCreated)
	answer(firstCard, true, http.StatusConflict)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	assertCandidate := func(id string) {
		t.Helper()
		logs.Reset()
		ask()
		if want := "candidate_answer_ids=[" + id + "]"; !strings.Contains(logs.String(), want) {
			t.Fatalf("unscoped candidate log lacks %s: %s", want, logs.String())
		}
	}
	assertCandidate(first)

	failed := ask()
	archiveAgentOnAnswer(t, failed.ID, f.agentID)
	answer(failed, true, http.StatusServiceUnavailable)
	dropArchiveAgentTrigger()
	dbfx.Exec(t, `UPDATE agent SET archived_at = NULL WHERE id = $1`, f.agentID)
	assertCandidate(first)

	tokenCard := ask()
	answer(tokenCard, false, http.StatusCreated)
	assertCandidate(first)

	newer := answer(ask(), true, http.StatusCreated)
	assertCandidate(newer)
	req := newRequest(http.MethodDelete, "/api/comments/"+newer, nil)
	testutil.Call(t, testHandler.DeleteComment, withURLParam(req, "commentId", newer)).Want(http.StatusNoContent)
	assertCandidate("")

	toRevoke := answer(ask(), true, http.StatusCreated)
	assertCandidate(toRevoke)
	for range 2 {
		req := newRequest(http.MethodDelete, "/api/comments/"+toRevoke+"/confirmed-answer", nil)
		req = req.WithContext(middleware.WithLoginSession(req.Context()))
		testutil.Call(t, testHandler.RevokeConfirmedAnswer, withURLParam(req, "commentId", toRevoke)).Want(http.StatusNoContent)
	}
	assertCandidate("")

	toExpire := answer(ask(), true, http.StatusCreated)
	dbfx.Exec(t, `UPDATE owner_decision SET expires_at = now() WHERE answer_id = $1`, toExpire)
	assertCandidate("")

	current := answer(ask(), true, http.StatusCreated)
	assertCandidate(current)
	newerIssue := newSupplementFixture(t, "gemini", "running", false)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), newerIssue.issueID)
	dbfx.Cleanup(t, `DELETE FROM owner_decision WHERE issue_id = $1`, newerIssue.issueID)
	dbfx.Exec(t, `UPDATE issue SET project_id = $2 WHERE id = $1`, newerIssue.issueID, projectID)
	newest := answer(askOn(newerIssue), true, http.StatusCreated)
	assertCandidate(newest)
	req = newRequest(http.MethodDelete, "/api/issues/"+newerIssue.issueID, nil)
	testutil.Call(t, testHandler.DeleteIssue, withURLParam(req, "id", newerIssue.issueID)).Want(http.StatusNoContent)
	assertCandidate("")
	current = answer(ask(), true, http.StatusCreated)
	assertCandidate(current)

	otherProject := uuidToString(dbid.NewV7())
	dbfx.Exec(t, `INSERT INTO project (id, workspace_id, title) VALUES ($1, $2, 'Other project')`, otherProject, testWorkspaceID)
	dbfx.Cleanup(t, `DELETE FROM project WHERE id = $1`, otherProject)
	other := newSupplementFixture(t, "codex", "running", false)
	dbfx.Exec(t, `UPDATE issue SET project_id = $2 WHERE id = $1`, other.issueID, otherProject)
	body := exportQuestionBody(other.triggerID)
	body["question"].(map[string]any)["gate"] = "unclear_request"
	logs.Reset()
	postAgentComment(t, other.issueID, other.agentID, other.taskID, body)
	if !strings.Contains(logs.String(), "candidate_answer_ids=[]") {
		t.Fatalf("other project must have no candidates: %s", logs.String())
	}

	dbfx.Exec(t, `UPDATE workspace SET settings = settings - 'owner_decision' WHERE id = $1`, testWorkspaceID)
	logs.Reset()
	ask()
	if strings.Contains(logs.String(), "owner decision candidates") {
		t.Fatal("disabled pilot emitted a decision log")
	}
}
