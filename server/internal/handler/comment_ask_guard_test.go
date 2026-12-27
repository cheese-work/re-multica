package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/multica-ai/multica/server/internal/agentquestion"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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

// warn holds nothing back and tells the agent how to ask.
func TestCreateCommentAskGuardWarns(t *testing.T) {
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere(`issue_id = $1`), f.issueID)

	var previous []byte
	if err := testPool.QueryRow(context.Background(), `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous); err != nil {
		t.Fatalf("read workspace settings: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $2 WHERE id = $1`, testWorkspaceID, previous)
	})
	dbfx.Exec(t, `UPDATE workspace SET settings = '{"ask_guard_mode":"warn"}'::jsonb WHERE id = $1`, testWorkspaceID)

	tagged := postAgentComment(t, f.issueID, f.agentID, f.taskID, map[string]any{
		"content":   "[@Owner](mention://member/" + testUserID + ") please merge the pull request.",
		"parent_id": f.triggerID,
	})
	if tagged.AskGuardNotice != warnedMentionNotice {
		t.Fatalf("mention notice = %q", tagged.AskGuardNotice)
	}

	req := agentRequest(http.MethodPost, "/api/issues/"+f.issueID+"/comments", exportQuestionBody(f.triggerID), f.agentID, f.taskID)
	var asked CommentResponse
	testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID)).Want(http.StatusCreated).JSON(&asked)
	if asked.AskGuardNotice != ungatedQuestionNotice {
		t.Fatalf("card notice = %q", asked.AskGuardNotice)
	}
}

func TestUpdateWorkspaceRejectsInvalidAskGuardMode(t *testing.T) {
	const stored = `SELECT count(*) FROM workspace WHERE id = $1 AND settings->>'ask_guard_mode' = 'strict'`
	req := newRequest(http.MethodPatch, "/api/workspaces/"+testWorkspaceID, map[string]any{"settings": map[string]any{"ask_guard_mode": "strict"}})
	res := testutil.Call(t, testHandler.UpdateWorkspace, withURLParam(req, "id", testWorkspaceID)).Want(http.StatusBadRequest)
	if !strings.Contains(res.Body.String(), "ask_guard_mode must be off, warn or block") {
		t.Fatalf("refusal = %s", res.Body)
	}
	if n := dbfx.Count(t, stored, testWorkspaceID); n != 0 {
		t.Fatal("the invalid mode was stored")
	}
}

// The new classifier records the case in the saved card even when legacy guard mode is off.
func TestQuestionGuardLogOnly(t *testing.T) {
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere(`issue_id = $1`), f.issueID)
	var previous []byte
	if err := testPool.QueryRow(context.Background(), `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $2 WHERE id = $1`, testWorkspaceID, previous)
	})
	dbfx.Exec(t, `UPDATE workspace SET settings = '{"ask_guard_mode":"off"}'::jsonb WHERE id = $1`, testWorkspaceID)
	for _, gate := range []string{"", "access", "permissions", "secrets", "spend", "production_deploy", "destructive", "client_release", "design", "unclear_request"} {
		body := exportQuestionBody(f.triggerID)
		q := body["question"].(map[string]any)
		q["gate"] = gate
		q["review_candidate"] = gate != "" // Client cannot forge the observation.
		var asked CommentResponse
		req := agentRequest(http.MethodPost, "/api/issues/"+f.issueID+"/comments", body, f.agentID, f.taskID)
		testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID)).Want(http.StatusCreated).JSON(&asked)
		var saved agentquestion.Payload
		if err := json.Unmarshal(asked.Question, &saved); err != nil {
			t.Fatal(err)
		}
		if saved.ReviewCandidate != (gate == "") {
			t.Fatalf("gate %q: saved %s", gate, asked.Question)
		}
		var stored []byte
		if err := testPool.QueryRow(context.Background(), `SELECT question FROM comment WHERE id = $1`, asked.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(stored), `"review_candidate":`) {
			t.Fatalf("audit missing: %s", stored)
		}
	}
}

func TestQuestionRefusalShadowRecord(t *testing.T) {
	f := newSupplementFixture(t, "claude", "running", false)
	var previous []byte
	if err := testPool.QueryRow(t.Context(), `SELECT settings FROM workspace WHERE id=$1`, testWorkspaceID).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings=$2 WHERE id=$1`, testWorkspaceID, previous)
	})
	dbfx.Exec(t, `UPDATE workspace SET settings='{"ask_guard_mode":"block"}'::jsonb WHERE id=$1`, testWorkspaceID)
	body := exportQuestionBody(f.triggerID)
	before := dbfx.Count(t, `SELECT count(*) FROM comment WHERE issue_id=$1`, f.issueID)
	activityBefore := dbfx.Count(t, `SELECT count(*) FROM activity_log WHERE issue_id=$1`, f.issueID)
	inboxBefore := dbfx.Count(t, `SELECT count(*) FROM inbox_item WHERE issue_id=$1`, f.issueID)
	req := agentRequest(http.MethodPost, "/api/issues/"+f.issueID+"/comments", body, f.agentID, f.taskID)
	testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID)).Want(http.StatusUnprocessableEntity)
	if n := dbfx.Count(t, `SELECT count(*) FROM question_refusal WHERE issue_id=$1`, f.issueID); n != 1 {
		t.Fatalf("refused card: records=%d want 1", n)
	}
	var question []byte
	var agent, task string
	var stamped bool
	if err := testPool.QueryRow(t.Context(), `SELECT question,agent_id::text,task_id::text,created_at IS NOT NULL FROM question_refusal WHERE issue_id=$1`, f.issueID).Scan(&question, &agent, &task, &stamped); err != nil {
		t.Fatal(err)
	}
	var p agentquestion.Payload
	if err := json.Unmarshal(question, &p); err != nil {
		t.Fatal(err)
	}
	if !p.ReviewCandidate || p.Text != body["content"] || len(p.Questions) != 1 || agent != f.agentID || task != f.taskID || !stamped {
		t.Fatalf("incomplete audit: %s agent=%s task=%s", question, agent, task)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM comment WHERE issue_id=$1`, f.issueID); n != before {
		t.Fatal("refusal created a comment")
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM activity_log WHERE issue_id=$1`, f.issueID); n != activityBefore {
		t.Fatal("refusal created timeline activity")
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM inbox_item WHERE issue_id=$1`, f.issueID); n != inboxBefore {
		t.Fatal("refusal created inbox item")
	}
	var listed struct {
		Refusals []struct {
			ID       string
			Question agentquestion.Payload
		}
	}
	get := newRequest(http.MethodGet, "/", nil)
	testutil.Call(t, testHandler.ListQuestionRefusals, withURLParam(get, "id", f.issueID)).Want(http.StatusOK).JSON(&listed)
	if len(listed.Refusals) != 1 || !listed.Refusals[0].Question.ReviewCandidate {
		t.Fatalf("list missing card: %+v", listed)
	}
	get = newRequest(http.MethodGet, "/?after="+listed.Refusals[0].ID, nil)
	testutil.Call(t, testHandler.ListQuestionRefusals, withURLParam(get, "id", f.issueID)).Want(http.StatusOK).JSON(&listed)
	if len(listed.Refusals) != 0 {
		t.Fatal("cursor repeated card")
	}
	// A stricter legacy refusal without a recommendation remains distinct.
	body["question"].(map[string]any)["questions"].([]map[string]any)[0]["options"].([]map[string]any)[0]["recommended"] = false
	req = agentRequest(http.MethodPost, "/", body, f.agentID, f.taskID)
	testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID)).Want(http.StatusUnprocessableEntity)
	if n := dbfx.Count(t, `SELECT count(*) FROM question_refusal WHERE issue_id=$1 AND question->>'review_candidate'='false'`, f.issueID); n != 1 {
		t.Fatal("legacy-only refusal not distinguished")
	}
	// Scoped database failure: the blocked card must never become a comment.
	trigger := fmt.Sprintf(`CREATE FUNCTION question_refusal_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.issue_id='%s'::uuid THEN RAISE EXCEPTION 'test refusal write failure'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER question_refusal_fail BEFORE INSERT ON question_refusal FOR EACH ROW EXECUTE FUNCTION question_refusal_fail();`, f.issueID)
	if err := testutil.ExecDDL(t.Context(), testPool, trigger); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testutil.ExecDDL(context.Background(), testPool, `DROP TRIGGER question_refusal_fail ON question_refusal; DROP FUNCTION question_refusal_fail();`); err != nil {
			t.Error(err)
		}
	})
	req = agentRequest(http.MethodPost, "/", body, f.agentID, f.taskID)
	testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID)).Want(http.StatusServiceUnavailable)
	if n := dbfx.Count(t, `SELECT count(*) FROM question_refusal WHERE issue_id=$1`, f.issueID); n != 2 {
		t.Fatal("failed insert created a record")
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM comment WHERE issue_id=$1`, f.issueID); n != before {
		t.Fatal("failed audit admitted a card")
	}

	if err := testHandler.Queries.DeleteIssueDependents(t.Context(), db.DeleteIssueDependentsParams{ID: parseUUID(f.issueID), WorkspaceID: parseUUID(testWorkspaceID)}); err != nil {
		t.Fatal(err)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM question_refusal WHERE issue_id=$1`, f.issueID); n != 0 {
		t.Fatal("issue deletion retained audit")
	}
}

func TestQuestionRefusalReadAccess(t *testing.T) {
	f := newPrivateProjectFixture(t)
	read := func(user, workspace, path string) *testutil.Response {
		req := asUser(newRequest(http.MethodGet, path, nil), user)
		req.Header.Set("X-Workspace-ID", workspace)
		return testutil.Call(t, testHandler.ListQuestionRefusals, withURLParam(req, "id", f.secretIssue))
	}
	read(f.insider, testWorkspaceID, "/").Want(http.StatusOK)
	read(f.outsider, testWorkspaceID, "/").Want(http.StatusNotFound)
	read(f.outsideAdmin, testWorkspaceID, "/").Want(http.StatusNotFound)
	read(f.insider, "00000000-0000-0000-0000-000000000000", "/").Want(http.StatusNotFound)
	read(f.insider, testWorkspaceID, "/?after=broken").Want(http.StatusBadRequest)
}
