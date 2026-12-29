package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/connectedapps"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestConnectorProject_GenericResourcesCannotCreateLink(t *testing.T) {
	projectID := dbfx.Project(t, "connector link")
	req := newRequest(http.MethodPost, "/api/projects/"+projectID+"/resources", map[string]any{
		"resource_type": "connector",
		"resource_ref":  map[string]string{"slug": "sub2api"},
	})
	w := httptest.NewRecorder()
	testHandler.CreateProjectResource(w, withURLParam(req, "id", projectID))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unknown resource_type") {
		t.Fatalf("generic POST = %d %s; want unknown resource_type", w.Code, w.Body.String())
	}
	t.Logf("generic POST = %d: %s", w.Code, w.Body.String())
}

func connectorProjectRequest(t *testing.T, user, method, slug, project string, session bool) *http.Request {
	t.Helper()
	path := "/api/apps/connectors/" + slug + "/project"
	if project != "" {
		path += "/" + project
	}
	req := appsReqAs(t, user, method, path, nil)
	if session {
		req = req.WithContext(middleware.WithLoginSession(req.Context()))
	}
	return withURLParams(req, "slug", slug, "projectId", project)
}

func TestConnectorProject_Management(t *testing.T) {
	const slug = "test-connector"
	f := newRemoteAppsFixture(t, func(cfg *connectedapps.Config) {
		cfg.Connectors = []connectedapps.Connector{
			{Slug: slug, WorkspaceID: testWorkspaceID, RunReadable: true},
			{Slug: "numbers", WorkspaceID: testWorkspaceID},
		}
	})
	project := dbfx.Project(t, "selected project")
	other := dbfx.Project(t, "other project")
	privateProject := dbfx.Project(t, "private project", testutil.Cols{"visibility": "private"})
	addProjectMemberRow(t, privateProject, f.member)
	ctx := context.Background()
	params := db.ListConnectorLinksParams{WorkspaceID: parseUUID(testWorkspaceID), Slug: slug}
	t.Cleanup(func() {
		links, _ := f.h.Queries.ListConnectorLinks(ctx, params)
		for _, link := range links {
			_ = f.h.Queries.DeleteProjectResource(ctx, link.ID)
		}
	})
	assertLink := func(expected string) {
		t.Helper()
		req := connectorProjectRequest(t, testUserID, http.MethodGet, slug, "", true)
		var response struct {
			ProjectID *string `json:"project_id"`
		}
		testutil.Call(t, f.h.ConnectorProject, req).Want(http.StatusOK).JSON(&response)
		if expected == "" && response.ProjectID == nil {
			return
		}
		if response.ProjectID == nil || *response.ProjectID != expected {
			t.Fatalf("link GET = %v, want %q", response.ProjectID, expected)
		}
	}
	assertLink("")
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		for _, tc := range []struct {
			name, user, source, connector, project string
			session                                bool
			status                                 int
		}{
			{"personal token", testUserID, "", slug, project, false, http.StatusForbidden},
			{"agent run", testUserID, "task_token", slug, project, false, http.StatusForbidden},
			{"MCP caller", testUserID, "mcp", slug, project, false, http.StatusForbidden},
			{"project manager without connector management", f.member, "", slug, privateProject, true, http.StatusForbidden},
			{"connector manager outside private project", testUserID, "", slug, privateProject, true, http.StatusNotFound},
			{"Numbers connector", testUserID, "", "numbers", project, true, http.StatusNotFound},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				req := connectorProjectRequest(t, tc.user, method, tc.connector, tc.project, tc.session)
				req.Header.Set("X-Actor-Source", tc.source)
				testutil.Call(t, f.h.ConnectorProject, req).Want(tc.status)
			})
		}
	}
	assertLink("")
	for range 2 {
		testutil.Call(t, f.h.ConnectorProject, connectorProjectRequest(t, testUserID, http.MethodPut, slug, project, true)).Want(http.StatusNoContent)
	}
	assertLink(project)
	links, err := f.h.Queries.ListConnectorLinks(ctx, params)
	if err != nil || len(links) != 1 {
		t.Fatalf("retry must leave exactly one link: %v %v", links, err)
	}
	genericReq := withURLParams(appsReqAs(t, testUserID, http.MethodDelete, "/api/projects/"+project+"/resources", nil),
		"id", project, "resourceId", uuidToString(links[0].ID))
	testutil.Call(t, f.h.DeleteProjectResource, genericReq).Want(http.StatusNotFound)
	listReq := withURLParam(appsReqAs(t, testUserID, http.MethodGet, "/api/projects/"+project+"/resources", nil),
		"id", project)
	var resources struct {
		Resources []ProjectResourceResponse `json:"resources"`
	}
	testutil.Call(t, f.h.ListProjectResources, listReq).Want(http.StatusOK).JSON(&resources)
	if len(resources.Resources) != 0 {
		t.Fatalf("connector link appeared in project resources: %v", resources.Resources)
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		testutil.Call(t, f.h.ConnectorProject, connectorProjectRequest(t, testUserID, method, slug, other, true)).Want(http.StatusConflict)
	}
	assertLink(project)
	for range 2 {
		testutil.Call(t, f.h.ConnectorProject, connectorProjectRequest(t, testUserID, http.MethodDelete, slug, project, true)).Want(http.StatusNoContent)
	}
	assertLink("")
}
