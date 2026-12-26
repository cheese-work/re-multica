package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"strings"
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

func TestDeploymentReadRouteIsRegistered(t *testing.T) {
	resp := authRequest(t, "GET", "/api/deployments", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestDeploymentCLIAgainstAuthenticatedServer(t *testing.T) {
	binary := os.Getenv("MULTICA_TEST_CLI")
	if binary == "" {
		t.Skip("set MULTICA_TEST_CLI to the binary built from this checkout")
	}
	resp := authRequest(t, "POST", "/api/deployments/record", map[string]any{"repository": "acme/cli-check", "sha": "0123456789abcdef0123456789abcdef01234567"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.Status)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM github_deployment_state WHERE workspace_id=$1 AND repo_name='cli-check'`, testWorkspaceID)
	})
	cmd := exec.Command(binary, "deployment", "--output", "json", "--server-url", testServer.URL, "--workspace-id", testWorkspaceID)
	agentID := getAgentID(t)
	token := mintAgentTaskToken(t, agentID, ensureAgentTask(t, agentID), testUserID)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"MULTICA_TOKEN=" + token, "HOME=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("CLI: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "cli-check") || !strings.Contains(string(out), "0123456789abcdef0123456789abcdef01234567") || !strings.Contains(string(out), "manual") {
		t.Fatalf("unexpected CLI output: %s", out)
	}
}
