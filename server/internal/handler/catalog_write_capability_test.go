package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestWorkspaceCatalogWriteAccessParity(t *testing.T) {
	property := createTestProperty(t, map[string]any{"name": "Catalog parity seed", "type": "text"})
	for _, tc := range []struct {
		role string
		deny int
	}{
		{role: "owner"},
		{role: "admin"},
		{role: "member", deny: http.StatusForbidden},
		{role: "guest", deny: http.StatusForbidden},
		{role: "outsider", deny: http.StatusNotFound},
	} {
		t.Run(tc.role, func(t *testing.T) {
			userID := dbfx.User(t, "Catalog "+tc.role, "catalog-parity-"+tc.role+"@example.org")
			if tc.role != "outsider" {
				dbfx.Member(t, testWorkspaceID, userID, tc.role)
			}
			want := func(ok int) int {
				if tc.deny != 0 {
					return tc.deny
				}
				return ok
			}

			created := testutil.Call(t, testHandler.CreateProperty, newRequestAs(userID, http.MethodPost,
				"/api/properties", map[string]any{"name": "Catalog " + tc.role, "type": "text"},
			)).Want(want(http.StatusCreated))
			if tc.deny == 0 {
				var prop PropertyResponse
				created.JSON(&prop)
				t.Cleanup(func() { deleteTestProperty(t, prop.ID) })
			}
			testutil.Call(t, testHandler.UpdateProperty, withURLParam(newRequestAs(userID, http.MethodPatch,
				"/api/properties/"+property.ID, map[string]any{"description": tc.role},
			), "id", property.ID)).Want(want(http.StatusOK))

			actionName := "Public parity " + tc.role
			dbfx.Cleanup(t, "DELETE FROM quick_action WHERE workspace_id = $1 AND name = $2", testWorkspaceID, actionName)
			testutil.Call(t, testHandler.CreateQuickAction, newRequestAs(userID, http.MethodPost,
				"/api/quick-actions", map[string]any{"name": actionName, "prompt": "Check", "visibility": "public"},
			)).Want(want(http.StatusCreated))

			seedAction := func(visibility string) string {
				t.Helper()
				return dbfx.Insert(t, "quick_action", testutil.Cols{
					"workspace_id": testWorkspaceID, "created_by_type": "member", "created_by_id": userID,
					"name": tc.role + " " + visibility, "prompt": "Check", "assignee_type": "", "visibility": visibility,
				})
			}
			publicID, privateID := seedAction("public"), seedAction("private")
			update := func(id, visibility string) {
				t.Helper()
				result := testutil.Call(t, testHandler.UpdateQuickAction, withURLParam(newRequestAs(userID, http.MethodPatch,
					"/api/quick-actions/"+id, map[string]any{"visibility": " " + visibility + " "},
				), "id", id)).Want(want(http.StatusOK))
				if tc.deny == 0 {
					var updated QuickActionResponse
					result.JSON(&updated)
					if updated.Visibility != visibility {
						t.Fatalf("visibility = %q, want %q", updated.Visibility, visibility)
					}
				}
			}
			update(publicID, "private")
			update(privateID, "public")
			deleteID := seedAction("public")
			testutil.Call(t, testHandler.DeleteQuickAction, withURLParam(newRequestAs(userID, http.MethodDelete,
				"/api/quick-actions/"+deleteID, nil,
			), "id", deleteID)).Want(want(http.StatusNoContent))
		})
	}
}
