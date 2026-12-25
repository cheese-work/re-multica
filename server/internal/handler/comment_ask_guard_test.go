package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// The agent hears about a blocking ask guard in the response to its own call:
// a tag notifies nobody, and a card without a gate is refused.
func TestCreateCommentAskGuard(t *testing.T) {
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere(`issue_id = $1`), f.issueID)

	var previous []byte
	if err := testPool.QueryRow(context.Background(), `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous); err != nil {
		t.Fatalf("read workspace settings: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $2 WHERE id = $1`, testWorkspaceID, previous)
	})
	dbfx.Exec(t, `UPDATE workspace SET settings = '{"ask_guard_mode":"block"}'::jsonb WHERE id = $1`, testWorkspaceID)

	tagged := postAgentComment(t, f.issueID, f.agentID, f.taskID, map[string]any{
		"content":   "[@Owner](mention://member/" + testUserID + ") please merge the pull request.",
		"parent_id": f.triggerID,
	})
	if tagged.AskGuardNotice != mutedMentionNotice {
		t.Fatalf("notice = %q", tagged.AskGuardNotice)
	}

	ask := func(body map[string]any) *testutil.Response {
		req := agentRequest(http.MethodPost, "/api/issues/"+f.issueID+"/comments", body, f.agentID, f.taskID)
		return testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID))
	}
	body := exportQuestionBody(f.triggerID)
	refused := ask(body).Want(http.StatusUnprocessableEntity)
	if !strings.Contains(refused.Body.String(), "production_deploy") {
		t.Fatalf("refusal should name the gates, got %s", refused.Body)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM comment WHERE issue_id = $1 AND question IS NOT NULL`, f.issueID); n != 0 {
		t.Fatalf("a refused card must not be stored, got %d", n)
	}

	body["question"].(map[string]any)["gate"] = "product"
	var asked CommentResponse
	ask(body).Want(http.StatusCreated).JSON(&asked)
	if asked.AskGuardNotice != "" || !strings.Contains(string(asked.Question), `"gate"`) {
		t.Fatalf("gated card: notice %q, question %s", asked.AskGuardNotice, asked.Question)
	}
}
