package handler

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// askToAddApp has the fixture's run ask its approver to add an app the agent
// does not have yet, and returns the request id.
func (f *appsFixture) askToAddApp(t *testing.T, app string) string {
	t.Helper()
	if _, text, isErr := f.gateway(t, f.token(t), "apps_request_connection", map[string]any{"app": app}); isErr {
		t.Fatalf("ask for %s: %s", app, text)
	}
	var id string
	dbfx.QueryRow(t, `SELECT id FROM app_action_request WHERE task_id=$1 AND kind='connect' AND toolkit_slug=$2`, f.taskID, app).Scan(&id)
	return id
}

func (f *appsFixture) decide(t *testing.T, userID, requestID, decision string) *testutil.Response {
	t.Helper()
	req := withURLParam(appsReqAs(t, userID, http.MethodPost, "/api/app-requests/"+requestID+"/"+decision, nil), "id", requestID)
	if decision == "approve" {
		return testutil.Call(t, f.h.ApproveAppRequest, req)
	}
	return testutil.Call(t, f.h.RejectAppRequest, req)
}

func (f *appsFixture) resumeCount(t *testing.T) int {
	t.Helper()
	return dbfx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE agent_id=$1 AND issue_id=$2 AND trigger_evidence_kind='app_action_request'`, f.agentID, f.issueID)
}

// A request past its deadline cannot be decided even before the expiry sweep
// runs: the decision is refused and nothing is granted or resumed.
func TestConnectedApps_ExpiredRequestCannotBeDecided(t *testing.T) {
	for _, decision := range []string{"approve", "reject"} {
		t.Run(decision, func(t *testing.T) {
			f := newAppsFixture(t)
			id := f.askToAddApp(t, "gmail")
			dbfx.Exec(t, `UPDATE app_action_request SET expires_at = now() - interval '1 minute' WHERE id=$1`, id)

			f.decide(t, testUserID, id, decision).Want(http.StatusGone)
			if n := dbfx.Count(t, `SELECT count(*) FROM agent_app WHERE agent_id=$1`, f.agentID); n != 0 {
				t.Fatalf("expired request attached %d apps", n)
			}
			if n := f.resumeCount(t); n != 0 {
				t.Fatalf("expired request resumed the agent %d times", n)
			}
			if got := f.requestStatus(t, id); got != "pending" {
				t.Fatalf("status = %s, want pending until the sweep expires it", got)
			}
		})
	}
}

// Opposite choices racing on one request settle once: one wins, the other is
// told the request is no longer pending, and the agent resumes once.
func TestConnectedApps_CompetingDecisionsSettleOnce(t *testing.T) {
	f := newAppsFixture(t)
	id := f.askToAddApp(t, "gmail")

	codes := make([]int, 4)
	var wg sync.WaitGroup
	for i, decision := range []string{"approve", "reject", "approve", "reject"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = f.decide(t, testUserID, id, decision).Code
		}()
	}
	wg.Wait()
	won := 0
	for _, code := range codes {
		switch code {
		case http.StatusOK:
			won++
		case http.StatusConflict:
		default:
			t.Fatalf("decision codes = %v", codes)
		}
	}
	if won != 1 {
		t.Fatalf("decision codes = %v, want exactly one 200", codes)
	}
	status := f.requestStatus(t, id)
	apps := dbfx.Count(t, `SELECT count(*) FROM agent_app WHERE agent_id=$1`, f.agentID)
	if (status == "approved") != (apps == 1) || apps > 1 || !strings.Contains("approved rejected", status) {
		t.Fatalf("status %s with %d apps attached", status, apps)
	}
	if n := f.resumeCount(t); n != 1 {
		t.Fatalf("agent resumed %d times, want 1", n)
	}
}

func (f *appsFixture) comment(t *testing.T, issueID string) string {
	t.Helper()
	var id string
	dbfx.QueryRow(t, `INSERT INTO comment (workspace_id, issue_id, author_type, author_id, content)
		VALUES ($1, $2, 'member', $3, 'please check my inbox') RETURNING id`, testWorkspaceID, issueID, testUserID).Scan(&id)
	return id
}

// A request names the issue comment that started its run, so the card renders
// on that comment. A trigger comment of another issue is never trusted.
func TestConnectedApps_RequestNamesItsSourceComment(t *testing.T) {
	f := newAppsFixture(t)
	source := f.comment(t, f.issueID)
	dbfx.Exec(t, `UPDATE agent_task_queue SET trigger_comment_id=$1 WHERE id=$2`, source, f.taskID)
	id := f.askToAddApp(t, "gmail")

	reqs := f.listRequests(t, testUserID)
	if len(reqs) != 1 || reqs[0].ID != id || reqs[0].SourceCommentID == nil || *reqs[0].SourceCommentID != source ||
		reqs[0].TaskID == nil || *reqs[0].TaskID != f.taskID {
		t.Fatalf("requests = %+v, want source comment %s and task %s", reqs, source, f.taskID)
	}

	// A request without a run (a member's own ask) carries neither field.
	dbfx.Exec(t, `INSERT INTO app_action_request (workspace_id, kind, issue_id, approver_user_id, account_scope, toolkit_slug, expires_at)
		VALUES ($1, 'connect', $2, $3, 'personal', 'notion', now() + interval '1 day')`, testWorkspaceID, f.issueID, testUserID)
	for _, r := range f.listRequests(t, testUserID) {
		if r.ToolkitSlug == "notion" && (r.TaskID != nil || r.SourceCommentID != nil) {
			t.Fatalf("request without a run = %+v", r)
		}
	}

	other := createTestIssue(t, "another issue", "todo", "medium")
	t.Cleanup(func() { deleteTestIssue(t, other) })
	dbfx.Exec(t, `UPDATE agent_task_queue SET trigger_comment_id=$1 WHERE id=$2`, f.comment(t, other), f.taskID)
	for _, r := range f.listRequests(t, testUserID) {
		if r.SourceCommentID != nil {
			t.Fatalf("foreign trigger comment leaked: %+v", r)
		}
	}
}
