package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestDoneResolvesAgentOnlyThreads(t *testing.T) {
	issue := dbfx.Issue(t, "Auto-resolve")
	agent := dbfx.Agent(t, "Thread author", testRuntimeID)
	add := func(parent, author, content string) string {
		cols := testutil.Cols{"author_type": author}
		if author == "agent" {
			cols["author_id"] = agent
		}
		if parent != "" {
			cols["parent_id"] = parent
		}
		return dbfx.Comment(t, issue, content, cols)
	}
	result := add("", "agent", "Original handoff")
	settled := add("", "agent", "Implementation")
	add(settled, "agent", "Review")
	human := add("", "agent", "Discussion")
	add(human, "member", "Still checking")
	mention := add("", "agent", "Handoff")
	add(mention, "agent", "[@Owner](mention://member/"+testUserID+") please check")
	everyone := add("", "agent", "Request")
	add(everyone, "agent", "[@all](mention://all/all) please check")
	question := add("", "agent", "Decision")
	q := add(question, "agent", "Choose one")
	dbfx.Exec(t, "UPDATE comment SET question = '{}'::jsonb WHERE id = $1", q)
	manual := add("", "agent", "Manual discussion")
	manualReply := add(manual, "agent", "Manual conclusion")
	resolveCommentHTTP(t, manualReply)
	answered := add("", "agent", "Answered question")
	dbfx.Exec(t, "UPDATE comment SET question = '{}'::jsonb, question_answered_at = now() WHERE id = $1", answered)
	add(result, "agent", "Final result")
	add(human, "member", "Thanks")

	setStatus := func(status string) {
		dbfx.Exec(t, "UPDATE issue SET status = $2 WHERE id = $1", issue, status)
	}
	setStatus("in_progress")
	if commentResolved(t, settled) {
		t.Fatal("open issue resolved its agent-only thread")
	}
	setStatus("cancelled")
	if commentResolved(t, settled) {
		t.Fatal("cancelled issue resolved its agent-only thread")
	}
	setStatus("in_progress")
	wakeup := dbfx.Insert(t, "issue_wakeup", testutil.Cols{
		"id": testutil.Raw("gen_random_uuid()"), "workspace_id": testWorkspaceID, "issue_id": issue, "agent_id": agent,
		"created_by": testUserID, "instruction": "Check the resolution",
		"kind": "event", "mode": "continuous", "event_types": []string{"comment.resolved"},
	})
	updateIssueForTest(t, issue, map[string]any{"status": "done"}).Want(http.StatusOK)
	if runs := dbfx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id = $1", issue); runs != 0 {
		t.Errorf("closing agent-only threads scheduled %d runs", runs)
	}
	if receipts := dbfx.Count(t, "SELECT count(*) FROM issue_wakeup_receipt WHERE wakeup_id = $1", wakeup); receipts != 0 {
		t.Errorf("closing agent-only threads captured %d wakeup events", receipts)
	}
	if !commentResolved(t, settled) {
		t.Error("done issue did not resolve its agent-only thread")
	}
	for name, id := range map[string]string{
		"human reply": human, "human mention": mention, "@all": everyone,
		"open question": question, "manual conclusion": manual, "final result reply": result,
	} {
		if commentResolved(t, id) {
			t.Errorf("resolved root with %s", name)
		}
	}
	if !commentResolved(t, answered) {
		t.Error("thread with only an answered question should resolve")
	}
	if !commentResolved(t, manualReply) {
		t.Error("manual conclusion was cleared")
	}
	_, rows := listComments(t, issue, "fold=true")
	assertFolded(t, byID(rows)[settled], 1, "automatically resolved thread")
	created := doneTestReply(t, issue, settled)
	if commentResolved(t, settled) {
		t.Error("later reply did not reopen automatically resolved thread")
	}
	_, rows = listComments(t, issue, "fold=true")
	if _, ok := byID(rows)[created.ID]; !ok {
		t.Error("folded list hid a reply to an automatically resolved thread")
	}
	setStatus("done")
	dbfx.InsertNoID(t, "issue_status", testutil.Cols{
		"workspace_id": testWorkspaceID, "key": "rc1317_shipped", "name": "Shipped",
		"category": "done", "color": "#888888", "position": 99,
	}, "workspace_id = $1 AND key = $2", testWorkspaceID, "rc1317_shipped")
	setStatus("rc1317_shipped")
	if commentResolved(t, settled) {
		t.Error("an already-done issue resolved the reopened thread")
	}
}

func doneTestReply(t *testing.T, issue, parent string) CommentResponse {
	t.Helper()
	req := withURLParam(newRequest("POST", "/api/issues/"+issue+"/comments",
		map[string]any{"content": "New evidence", "parent_id": parent}), "id", issue)
	var reply CommentResponse
	testutil.Call(t, testHandler.CreateComment, req).Want(http.StatusCreated).JSON(&reply)
	return reply
}
