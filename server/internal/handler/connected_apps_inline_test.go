package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/connectedapps"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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

// At decision time the server re-checks everything a one-click decision rests
// on. Each refusal leaves the agent without the app and unresumed.
func TestConnectedApps_DecisionRefusals(t *testing.T) {
	noEffect := func(t *testing.T, f *appsFixture) {
		t.Helper()
		if n := dbfx.Count(t, `SELECT count(*) FROM agent_app WHERE agent_id=$1`, f.agentID); n != 0 {
			t.Fatalf("refused decision attached %d apps", n)
		}
		if n := f.resumeCount(t); n != 0 {
			t.Fatalf("refused decision resumed the agent %d times", n)
		}
	}

	t.Run("source issue no longer visible", func(t *testing.T) {
		f := newAppsFixture(t)
		dbfx.Exec(t, `UPDATE agent SET owner_id=$1 WHERE id=$2`, f.member, f.agentID)
		dbfx.Exec(t, `UPDATE agent_task_queue SET originator_user_id=$1, accountable_user_id=$1 WHERE id=$2`, f.member, f.taskID)
		account := fmt.Sprintf("ca_member_%d", testSeq.Add(1))
		if _, err := testHandler.Queries.UpsertUserComposioConnection(context.Background(), db.UpsertUserComposioConnectionParams{
			UserID: parseUUID(f.member), ToolkitSlug: "gmail", AuthConfigID: "ac_gmail", ConnectedAccountID: account, ComposioUserID: f.member,
		}); err != nil {
			t.Fatalf("seed member account: %v", err)
		}
		t.Cleanup(func() { dbfx.Exec(t, `DELETE FROM user_composio_connection WHERE connected_account_id=$1`, account) })
		id := f.askToAddApp(t, "gmail")
		project := dbfx.Project(t, "private source", testutil.Cols{"visibility": "private"})
		dbfx.Exec(t, `UPDATE issue SET project_id=$1 WHERE id=$2`, project, f.issueID)
		for _, decision := range []string{"approve", "reject"} {
			f.decide(t, f.member, id, decision).Want(http.StatusNotFound)
		}
		if got := f.requestStatus(t, id); got != "pending" {
			t.Fatalf("status = %s, want pending", got)
		}
		noEffect(t, f)
	})

	t.Run("source chat is someone else's", func(t *testing.T) {
		f := newAppsFixture(t)
		id := f.askToAddApp(t, "gmail")
		session := dbfx.ChatSession(t, f.agentID, testutil.Cols{"creator_id": f.member})
		dbfx.Exec(t, `UPDATE app_action_request SET issue_id=NULL, chat_session_id=$1 WHERE id=$2`, session, id)
		f.decide(t, testUserID, id, "approve").Want(http.StatusNotFound)
		noEffect(t, f)
	})

	t.Run("wrong actor", func(t *testing.T) {
		f := newAppsFixture(t)
		id := f.askToAddApp(t, "gmail")
		for _, decision := range []string{"approve", "reject"} {
			f.decide(t, f.member, id, decision).Want(http.StatusForbidden)
		}
		noEffect(t, f)
	})

	t.Run("wrong workspace", func(t *testing.T) {
		f := newAppsFixture(t)
		id := f.askToAddApp(t, "gmail")
		other := dbfx.Insert(t, "workspace", testutil.Cols{"name": "elsewhere", "slug": fmt.Sprintf("elsewhere-%d", testSeq.Add(1)), "issue_prefix": "ELS"})
		t.Cleanup(func() { dbfx.Exec(t, `DELETE FROM workspace WHERE id=$1`, other) })
		if _, err := f.h.ConnectedApps.Approve(context.Background(), parseUUID(other), parseUUID(testUserID), parseUUID(id), nil); !errors.Is(err, connectedapps.ErrRequestNotFound) {
			t.Fatalf("approve from another workspace: %v", err)
		}
		noEffect(t, f)
	})

	t.Run("target no longer allowed", func(t *testing.T) {
		f := newAppsFixture(t)
		id := f.askToAddApp(t, "gmail")
		dbfx.Exec(t, `INSERT INTO workspace_app_setting (workspace_id, catalog_mode, allowed_toolkits) VALUES ($1, 'custom', '{notion}')
			ON CONFLICT (workspace_id) DO UPDATE SET catalog_mode='custom', allowed_toolkits='{notion}'`, testWorkspaceID)
		t.Cleanup(func() { dbfx.Exec(t, `DELETE FROM workspace_app_setting WHERE workspace_id=$1`, testWorkspaceID) })
		f.decide(t, testUserID, id, "approve").Want(http.StatusForbidden)
		if got := f.requestStatus(t, id); got != "cancelled" {
			t.Fatalf("status = %s, want cancelled", got)
		}
		if n := dbfx.Count(t, `SELECT count(*) FROM agent_app WHERE agent_id=$1`, f.agentID); n != 0 {
			t.Fatalf("withdrawn request attached %d apps", n)
		}
	})

	t.Run("a declined request cannot become a grant", func(t *testing.T) {
		f := newAppsFixture(t)
		id := f.askToAddApp(t, "gmail")
		f.decide(t, testUserID, id, "reject").Want(http.StatusOK)
		f.decide(t, testUserID, id, "approve").Want(http.StatusConflict)
		if n := dbfx.Count(t, `SELECT count(*) FROM agent_app WHERE agent_id=$1`, f.agentID); n != 0 {
			t.Fatalf("stale approval attached %d apps", n)
		}
		if n := dbfx.Count(t, `SELECT count(*) FROM app_action_request WHERE id=$1 AND status='rejected' AND decided_by=$2`, id, testUserID); n != 1 {
			t.Fatalf("decision record count = %d, want 1", n)
		}
	})

	t.Run("others see the request redacted and cannot decide", func(t *testing.T) {
		f := newAppsFixture(t)
		f.askToAddApp(t, "gmail")
		for _, r := range f.listRequests(t, f.member) {
			if !r.Redacted || r.CanDecide || r.Arguments != nil {
				t.Fatalf("member sees %+v", r)
			}
		}
	})
}

// A connect-only request left pending after its app was removed from the
// agent cannot add the app back, by a stale click or by the connect callback.
func TestConnectedApps_StaleConnectCannotReaddApp(t *testing.T) {
	for _, via := range []string{"click", "callback"} {
		t.Run(via, func(t *testing.T) {
			f := newAppsFixture(t)
			dbfx.Exec(t, `INSERT INTO agent_app (workspace_id, agent_id, toolkit_slug, account_scope, level) VALUES ($1, $2, 'notion', 'personal', 'write')`, testWorkspaceID, f.agentID)
			id := f.askToAddApp(t, "notion")
			if id == "" {
				t.Fatal("no connect request was created")
			}
			dbfx.Exec(t, `DELETE FROM agent_app WHERE agent_id=$1 AND toolkit_slug='notion'`, f.agentID)
			account := fmt.Sprintf("ca_notion_%d", testSeq.Add(1))
			if _, err := testHandler.Queries.UpsertUserComposioConnection(context.Background(), db.UpsertUserComposioConnectionParams{
				UserID: parseUUID(testUserID), ToolkitSlug: "notion", AuthConfigID: "ac_notion", ConnectedAccountID: account, ComposioUserID: testUserID,
			}); err != nil {
				t.Fatalf("connect notion: %v", err)
			}
			t.Cleanup(func() { dbfx.Exec(t, `DELETE FROM user_composio_connection WHERE connected_account_id=$1`, account) })

			if via == "click" {
				f.decide(t, testUserID, id, "approve").Want(http.StatusForbidden)
			} else {
				f.h.ConnectedApps.ResolveConnectRequests(context.Background(), parseUUID(testWorkspaceID), parseUUID(testUserID), "notion")
			}
			if n := dbfx.Count(t, `SELECT count(*) FROM agent_app WHERE agent_id=$1 AND toolkit_slug='notion'`, f.agentID); n != 0 {
				t.Fatalf("stale connect request re-added the app (%d rows)", n)
			}
			if got := f.requestStatus(t, id); got != "cancelled" {
				t.Fatalf("status = %s, want cancelled", got)
			}
		})
	}
}
