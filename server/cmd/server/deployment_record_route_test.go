package main

import (
	"context"
	"net/http"
	"testing"
)

func TestDeploymentRecordRouteIsRegistered(t *testing.T) {
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM github_deployment_state WHERE workspace_id = $1 AND repo_name = 'route-check'`, testWorkspaceID)
	})
	resp := authRequest(t, "POST", "/api/deployments/record", map[string]any{
		"repository": "acme/route-check", "sha": "0123456789abcdef0123456789abcdef01234567",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}
