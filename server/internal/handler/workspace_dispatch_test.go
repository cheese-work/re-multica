package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// A dispatch policy that run admission (RC-329) cannot read is refused on
// write, so a typo never silently turns the workspace's gate off.
func TestUpdateWorkspaceRejectsInvalidDispatchPolicy(t *testing.T) {
	for _, policy := range []any{"on", map[string]any{"wip_cap": -1}, map[string]any{"paused_until": "tomorrow"}} {
		req := newRequest("PATCH", "/api/workspaces/"+testWorkspaceID, map[string]any{"settings": map[string]any{"dispatch": policy}})
		req = withURLParam(req, "id", testWorkspaceID)
		testutil.Call(t, testHandler.UpdateWorkspace, req).Want(http.StatusBadRequest)
	}
}
