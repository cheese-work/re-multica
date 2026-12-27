package handler

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestIssueStatusCatalogAccessParity(t *testing.T) {
	seedTestCatalog(t)
	statusID := uuid.NewString()
	const path = "/api/issue-statuses"
	routes := []struct {
		name, method, path string
		handler            http.HandlerFunc
		allowedCode        int
		allowedError       string
	}{
		{"list", http.MethodGet, path, testHandler.ListIssueStatuses, http.StatusOK, ""},
		{"create", http.MethodPost, path, testHandler.CreateIssueStatus, http.StatusBadRequest, "invalid request body"},
		{"reorder", http.MethodPatch, path + "/reorder", testHandler.ReorderIssueStatuses, http.StatusBadRequest, "invalid request body"},
		{"update", http.MethodPatch, path + "/" + statusID, testHandler.UpdateIssueStatus, http.StatusNotFound, "issue status not found"},
		{"archive", http.MethodDelete, path + "/" + statusID, testHandler.ArchiveIssueStatus, http.StatusNotFound, "issue status not found"},
	}

	for _, role := range []string{"owner", "admin", "member", "guest", ""} {
		name := role
		if name == "" {
			name = "outsider"
		}
		t.Run(name, func(t *testing.T) {
			user := createTestUserAndMember(t, role)
			for _, route := range routes {
				t.Run(route.name, func(t *testing.T) {
					req := withURLParam(newRequestAs(user, route.method, route.path, nil), "id", statusID)
					wantCode, wantError := route.allowedCode, route.allowedError
					if role == "" {
						wantCode, wantError = http.StatusNotFound, "workspace not found"
					} else if route.method != http.MethodGet && (role == "member" || role == "guest") {
						wantCode, wantError = http.StatusForbidden, "insufficient permissions"
					}
					resp := testutil.Call(t, route.handler, req).Want(wantCode)
					if wantError != "" && resp.Map()["error"] != wantError {
						t.Fatalf("expected %q, got %s", wantError, resp.Text())
					}
				})
			}
		})
	}

	for _, route := range routes {
		t.Run("invalid_workspace/"+route.name, func(t *testing.T) {
			req := withURLParam(newRequest(route.method, route.path, nil), "id", statusID)
			req.Header.Set("X-Workspace-ID", "invalid")
			resp := testutil.Call(t, route.handler, req).Want(http.StatusBadRequest)
			if resp.Map()["error"] != "invalid workspace id" {
				t.Fatalf("unexpected response: %s", resp.Text())
			}
		})
	}
}
