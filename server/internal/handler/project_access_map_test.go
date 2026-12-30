package handler

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestProjectAccessMapKeepsOtherRoomsAbsent(t *testing.T) {
	app := newPrivateProjectFixture(t)
	numbers := newPrivateProjectFixture(t)
	addProjectMemberRow(t, app.projectID, app.outsideAdmin)
	guest := createPlainMember(t, app.marker+"-guest@multica.test")
	dbfx.Exec(t, `UPDATE member SET role = 'guest' WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, guest)
	addProjectMemberRow(t, app.projectID, guest)
	addProjectMemberRow(t, numbers.projectID, app.insider)
	removeProjectMemberRow(t, numbers.projectID, testUserID)

	attach := func(project, label string) {
		dbfx.Insert(t, "project_resource", testutil.Cols{
			"project_id": project, "workspace_id": testWorkspaceID,
			"resource_type": "github_repo",
			"resource_ref":  `{"url":"https://github.com/example/sample.git"}`,
			"label":         label,
		})
	}
	attach(app.projectID, "visible-example")
	attach(numbers.projectID, "numbers-only-marker")

	read := func(project, user, viewAs string, browser bool) *testutil.Response {
		t.Helper()
		path := "/api/projects/" + project + "/access-map"
		if viewAs != "" {
			path += "?view_as=" + url.QueryEscape(viewAs)
		}
		req := withURLParam(asUser(newRequest(http.MethodGet, path, nil), user), "id", project)
		if browser {
			principal := middleware.Principal{CredentialType: middleware.CredentialSessionCookie,
				UserID: user, Client: auth.SessionClientLogin}
			req = req.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(req.Context()), principal))
		}
		return testutil.Call(t, inboxWorkspaceHandler(testHandler.GetProjectAccessMap), withGuestCapability(req))
	}

	visible := func(resp *testutil.Response) {
		t.Helper()
		resp.Want(http.StatusOK)
		if got := resp.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("access map Cache-Control = %q, want no-store", got)
		}
		var graph projectAccessMapResponse
		resp.JSON(&graph)
		if len(graph.Sources) != 1 || graph.Sources[0].Label == nil ||
			*graph.Sources[0].Label != "visible-example" {
			t.Fatalf("unexpected sources: %+v", graph.Sources)
		}
		if len(graph.People) != 4 || strings.Contains(resp.Body.String(), numbers.projectID) ||
			strings.Contains(resp.Body.String(), "numbers-only-marker") {
			t.Fatalf("unexpected app graph: %s", resp.Body.String())
		}
	}
	visible(read(app.projectID, app.insider, "", true))
	visible(read(app.projectID, guest, "", true))
	read(numbers.projectID, guest, "", true).Want(http.StatusNotFound)
	read(app.projectID, guest, app.insider, true).Want(http.StatusForbidden)
	visible(read(app.projectID, app.outsideAdmin, app.insider, true))
	read(numbers.projectID, app.outsideAdmin, app.insider, true).Want(http.StatusNotFound)
	read(app.projectID, app.outsideAdmin, numbers.insider, true).Want(http.StatusNotFound)
	read(app.projectID, app.insider, app.outsideAdmin, true).Want(http.StatusForbidden)
	read(app.projectID, app.outsideAdmin, app.insider, false).Want(http.StatusForbidden)

	removeProjectMemberRow(t, app.projectID, app.insider)
	read(app.projectID, app.outsideAdmin, app.insider, true).Want(http.StatusNotFound)
	read(app.projectID, app.insider, "", true).Want(http.StatusNotFound)
}
