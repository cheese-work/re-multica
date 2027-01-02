package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/spf13/cobra"
)

func TestRunIssueCancelTaskSendsReason(t *testing.T) {
	t.Chdir(t.TempDir())
	const runID = "aaaaaaaa-1111-4222-8333-444444444444"
	const reason = "Scheduled maintenance"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/tasks/"+runID+"/cancel" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["reason"] != reason {
			t.Errorf("body = %v, decode error = %v", body, err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "cancelled"})
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "workspace")
	t.Setenv("MULTICA_TOKEN", "test-token")
	cmd := &cobra.Command{Use: issueCancelTaskCmd.Use, RunE: issueCancelTaskCmd.RunE}
	cmd.Flags().AddFlagSet(issueCancelTaskCmd.Flags())
	cmd.SetArgs([]string{runID, "--reason", reason})
	t.Cleanup(func() { _ = issueCancelTaskCmd.Flags().Set("reason", "") })
	if _, err := captureStdout(t, cmd.Execute); err != nil {
		t.Fatal(err)
	}
}
