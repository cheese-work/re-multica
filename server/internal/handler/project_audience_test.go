package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func withAudienceTestSession(r *http.Request) *http.Request {
	return r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{
		CredentialType: middleware.CredentialSessionCookie, UserID: requestUserID(r),
	}))
}

func TestPrivateProjectAudienceWrites(t *testing.T) {
	for _, route := range []string{"delete issue project", "delete autopilot project", "issue", "move", "batch", "batch with labels", "autopilot", "visibility"} {
		t.Run(route, func(t *testing.T) {
			f := newPrivateProjectFixture(t)
			agent := dbfx.Agent(t, f.marker+" agent", testRuntimeID)
			autopilot := dbfx.Insert(t, "autopilot", testutil.Cols{
				"workspace_id": testWorkspaceID, "title": f.marker + " autopilot",
				"assignee_id": agent, "project_id": f.projectID, "execution_mode": "run_only",
				"created_by_type": "member", "created_by_id": testUserID,
			})
			if route == "delete autopilot project" {
				dbfx.Exec(t, testutil.DeleteIssueByID, f.secretIssue)
			}
			if route == "delete issue project" {
				dbfx.Exec(t, "DELETE FROM autopilot WHERE id=$1", autopilot)
			}
			var label string
			if route == "batch with labels" {
				label = dbfx.Insert(t, "issue_label", testutil.Cols{
					"workspace_id": testWorkspaceID, "name": f.marker + " label", "color": "#dddddd",
				})
			}
			assertHidden := func() {
				t.Helper()
				get, path, id := testHandler.GetIssue, "/api/issues/", f.secretIssue
				if strings.Contains(route, "autopilot") {
					get, path, id = testHandler.GetAutopilot, "/api/autopilots/", autopilot
				}
				r := withURLParam(asUser(newRequest(http.MethodGet, path+id, nil), f.outsider), "id", id)
				testutil.Call(t, get, r).Want(http.StatusNotFound)
			}
			call := func(credential middleware.CredentialType, confirmed bool) *httptest.ResponseRecorder {
				t.Helper()
				fields := map[string]any{"project_id": nil, "confirm_audience_expansion": confirmed}
				handler, method, path, id := testHandler.UpdateIssue, http.MethodPut, "/api/issues/", f.secretIssue
				switch route {
				case "delete issue project", "delete autopilot project":
					handler, method, path, id = testHandler.DeleteProject, http.MethodDelete, "/api/projects/", f.projectID
				case "visibility":
					handler, path, id = testHandler.UpdateProject, "/api/projects/", f.projectID
					fields = map[string]any{"visibility": "workspace", "confirm_audience_expansion": confirmed}
				case "autopilot":
					handler, path, id = testHandler.UpdateAutopilot, "/api/autopilots/", autopilot
				case "move":
					handler, method, path, id = testHandler.MoveIssue, http.MethodPost, "/api/issues/"+f.secretIssue+"/move", ""
					fields["before_id"], fields["after_id"] = nil, nil
				case "batch", "batch with labels":
					handler, method, path, id = testHandler.BatchUpdateIssues, http.MethodPost, "/api/issues/batch-update", ""
					fields = map[string]any{"issue_ids": []string{f.secretIssue}, "updates": fields}
					if route == "batch with labels" {
						fields["labels"] = map[string]any{"remove": []string{label}}
					}
				}
				r := newRequest(method, path+id, fields)
				if route == "move" {
					id = f.secretIssue
				}
				r = withURLParam(r, "id", id)
				r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: credential, UserID: testUserID}))
				if credential == middleware.CredentialTaskToken {
					r.Header.Set("X-Actor-Source", "task_token")
					r.Header.Set("X-Agent-ID", agent)
					task := dbfx.Task(t, agent, testutil.Cols{
						"status": "running", "issue_id": f.secretIssue, "runtime_id": handlerTestRuntimeID(t),
						"originator_user_id": testUserID, "accountable_user_id": testUserID,
					})
					r.Header.Set("X-Task-ID", task)
				}
				rec := httptest.NewRecorder()
				handler(rec, r)
				return rec
			}
			check := func(credential middleware.CredentialType, confirmed bool, want int, code string) {
				t.Helper()
				rec := call(credential, confirmed)
				if rec.Code != want || !strings.Contains(rec.Body.String(), code) {
					t.Fatalf("status %d, want %d with %q: %s", rec.Code, want, code, rec.Body.String())
				}
				assertHidden()
			}
			assertHidden()
			if strings.HasPrefix(route, "delete ") {
				check(middleware.CredentialSessionCookie, false, http.StatusConflict, "project_has_content")
				return
			}
			confirmation, refused := http.StatusConflict, http.StatusForbidden
			if strings.HasPrefix(route, "batch") {
				confirmation, refused = http.StatusOK, http.StatusOK
			}
			check(middleware.CredentialSessionCookie, false, confirmation, "audience_confirmation_required")
			check(middleware.CredentialPAT, true, refused, "audience_human_required")
			agentCode := "audience_human_required"
			if route == "visibility" {
				agentCode = "agents cannot change project access"
			}
			check(middleware.CredentialTaskToken, true, refused, agentCode)
			if rec := call(middleware.CredentialSessionCookie, true); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "audience_") {
				t.Fatalf("confirmed write: %d %s", rec.Code, rec.Body.String())
			}
			get, id := testHandler.GetIssue, f.secretIssue
			if route == "autopilot" {
				get, id = testHandler.GetAutopilot, autopilot
			}
			r := withURLParam(asUser(newRequest(http.MethodGet, "/", nil), f.outsider), "id", id)
			visible := httptest.NewRecorder()
			get(visible, r)
			if visible.Code != http.StatusOK || !strings.Contains(visible.Body.String(), f.marker) {
				t.Fatalf("confirmed content missing: %d %s", visible.Code, visible.Body.String())
			}
		})
	}
}

func TestProjectAudienceControls(t *testing.T) {
	t.Run("workspace project detaches and empty private project deletes", func(t *testing.T) {
		workspaceProject := dbfx.Project(t, "public project")
		issue := dbfx.Issue(t, "public project issue", testutil.Cols{"project_id": workspaceProject})
		privateProject := dbfx.Project(t, "empty private project", testutil.Cols{"visibility": "private"})
		addProjectMemberRow(t, privateProject, testUserID)
		for _, id := range []string{workspaceProject, privateProject} {
			r := withURLParam(newRequest(http.MethodDelete, "/api/projects/"+id, nil), "id", id)
			testutil.Call(t, testHandler.DeleteProject, r).Want(http.StatusNoContent)
		}
		var project *string
		dbfx.QueryRow(t, "SELECT project_id::text FROM issue WHERE id=$1", issue).Scan(&project)
		if project != nil {
			t.Fatalf("issue retained the deleted project: %s", *project)
		}
	})

	t.Run("other private project can have a narrower or broader audience", func(t *testing.T) {
		f := newPrivateProjectFixture(t)
		narrow := dbfx.Project(t, "narrow private project", testutil.Cols{"visibility": "private"})
		wide := dbfx.Project(t, "wider private project", testutil.Cols{"visibility": "private"})
		addProjectMemberRow(t, narrow, testUserID)
		addProjectMemberRow(t, wide, testUserID)
		addProjectMemberRow(t, wide, f.outsider)
		for _, move := range []struct {
			target string
			want   int
		}{
			{wide, http.StatusForbidden},
			{narrow, http.StatusOK},
		} {
			r := withURLParam(newRequest(http.MethodPut, "/api/issues/"+f.secretIssue, map[string]any{
				"project_id": move.target,
			}), "id", f.secretIssue)
			r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{
				CredentialType: middleware.CredentialPAT, UserID: testUserID,
			}))
			testutil.Call(t, testHandler.UpdateIssue, r).Want(move.want)
			view := withURLParam(asUser(newRequest(http.MethodGet, "/api/issues/"+f.secretIssue, nil), f.outsider), "id", f.secretIssue)
			testutil.Call(t, testHandler.GetIssue, view).Want(http.StatusNotFound)
		}
	})
}

func TestProjectAudienceChecksLockedVisibility(t *testing.T) {
	f := newPrivateProjectFixture(t)
	dbfx.Exec(t, "UPDATE project SET visibility='workspace' WHERE id=$1", f.projectID)
	held := beginHeldTx(t)
	if _, err := held.tx.Exec(t.Context(), "UPDATE project SET visibility='private' WHERE id=$1", f.projectID); err != nil {
		t.Fatal(err)
	}
	r := withURLParam(newRequest(http.MethodPut, "/api/issues/"+f.secretIssue, map[string]any{"project_id": nil}), "id", f.secretIssue)
	rec := runBehind(t, held, func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		testHandler.UpdateIssue(rec, withAudienceTestSession(r))
		return rec
	})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "audience_confirmation_required") {
		t.Fatalf("move across visibility change: %d %s", rec.Code, rec.Body.String())
	}
	view := withURLParam(asUser(newRequest(http.MethodGet, "/api/issues/"+f.secretIssue, nil), f.outsider), "id", f.secretIssue)
	testutil.Call(t, testHandler.GetIssue, view).Want(http.StatusNotFound)
}

func TestProjectAudienceArchivedAutopilotRelease(t *testing.T) {
	f := newPrivateProjectFixture(t)
	dbfx.Exec(t, testutil.DeleteIssueByID, f.secretIssue)
	agent := dbfx.Agent(t, f.marker+" agent", handlerTestRuntimeID(t))
	autopilot := dbfx.Insert(t, "autopilot", testutil.Cols{
		"workspace_id": testWorkspaceID, "title": f.marker + " historical autopilot",
		"assignee_id": agent, "project_id": f.projectID, "execution_mode": "run_only",
		"created_by_type": "member", "created_by_id": testUserID,
	})
	view := func(want int) {
		t.Helper()
		req := withURLParam(asUser(newRequest(http.MethodGet, "/api/autopilots/"+autopilot, nil), f.outsider), "id", autopilot)
		testutil.Call(t, testHandler.GetAutopilot, req).Want(want)
	}
	project := func(suffix string) *http.Request {
		return withURLParam(newRequest(http.MethodDelete, "/api/projects/"+f.projectID+suffix, nil), "id", f.projectID)
	}
	const confirmed = "?release_archived_autopilots=true"
	testutil.Call(t, testHandler.DeleteProject, withAudienceTestSession(project(confirmed))).Want(http.StatusConflict)
	testutil.Call(t, testHandler.DeleteAutopilot, withURLParam(newRequest(http.MethodDelete, "/api/autopilots/"+autopilot, nil), "id", autopilot)).Want(http.StatusNoContent)

	testutil.Call(t, testHandler.DeleteProject, withAudienceTestSession(project(""))).Want(http.StatusConflict)
	view(http.StatusNotFound)
	r := project(confirmed)
	r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: middleware.CredentialPAT, UserID: testUserID}))
	testutil.Call(t, testHandler.DeleteProject, r).Want(http.StatusForbidden)
	view(http.StatusNotFound)
	testutil.Call(t, testHandler.DeleteProject, withAudienceTestSession(project(confirmed))).Want(http.StatusNoContent)
	view(http.StatusOK)
}
