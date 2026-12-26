package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// RC-599: an agent run must say where a new issue goes.
func TestIssueCreateInAgentRunNeedsProjectOrParent(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		flags   map[string]string
		wantErr bool
	}{
		{name: "agent run, neither", env: map[string]string{"MULTICA_TASK_ID": "task-1"}, wantErr: true},
		{name: "agent run, empty parent", env: map[string]string{"MULTICA_AGENT_ID": "agent-1"}, flags: map[string]string{"parent": ""}, wantErr: true},
		{name: "explicit no project", env: map[string]string{"MULTICA_TASK_ID": "task-1"}, flags: map[string]string{"project": ""}},
		{name: "parent only", env: map[string]string{"MULTICA_TASK_ID": "task-1"}, flags: map[string]string{"parent": "11111111-1111-1111-1111-111111111111"}},
		{name: "quick-create", env: map[string]string{"MULTICA_TASK_ID": "task-1", "MULTICA_QUICK_CREATE_TASK_ID": "task-1"}},
		{name: "human"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var posted map[string]any
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method == http.MethodPost {
					raw, _ := io.ReadAll(r.Body)
					_ = json.Unmarshal(raw, &posted)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "11111111-1111-1111-1111-111111111111", "identifier": "RC-1", "title": "t"})
			}))
			defer srv.Close()
			t.Setenv("MULTICA_SERVER_URL", srv.URL)
			t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
			t.Setenv("MULTICA_TOKEN", "mat_test")
			for _, key := range []string{"MULTICA_TASK_ID", "MULTICA_AGENT_ID", "MULTICA_QUICK_CREATE_TASK_ID", "MULTICA_QUICK_CREATE_ATTACHMENT_IDS"} {
				t.Setenv(key, tc.env[key])
			}
			cmd := newIssueCreateTestCmd()
			_ = cmd.Flags().Set("title", "t")
			for name, value := range tc.flags {
				_ = cmd.Flags().Set(name, value)
			}

			err := runIssueCreate(cmd, nil)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "--project") || !strings.Contains(err.Error(), "multica project list") {
					t.Fatalf("error = %v, want one naming --project and multica project list", err)
				}
				if requests != 0 {
					t.Fatalf("sent %d requests before failing", requests)
				}
				return
			}
			if err != nil {
				t.Fatalf("runIssueCreate: %v", err)
			}
			_, explicitProject := tc.flags["project"]
			if _, ok := posted["project_id"]; ok != explicitProject {
				t.Fatalf("project_id sent: %v", posted)
			}
		})
	}
}

func TestAgentCommandsSendAllowRoleVariant(t *testing.T) {
	commands := map[string]*cobra.Command{"create": agentCreateCmd, "update": agentUpdateCmd, "copy": agentCopyCmd, "restore": agentRestoreCmd}
	for name, cmd := range commands {
		if cmd.Flags().Lookup("allow-role-variant") == nil {
			t.Errorf("agent %s lacks --allow-role-variant", name)
		}
	}
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "a-1", "name": "Rev (x)"})
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
	t.Setenv("MULTICA_TOKEN", "mat_test")

	cmd := &cobra.Command{Use: "restore"}
	cmd.Flags().Bool("allow-role-variant", false, "")
	cmd.Flags().String("output", "json", "")
	for _, allow := range []bool{false, true} {
		sent = nil
		if allow {
			_ = cmd.Flags().Set("allow-role-variant", "true")
		}
		if err := runAgentRestore(cmd, []string{"a-1"}); err != nil {
			t.Fatalf("runAgentRestore: %v", err)
		}
		if got := sent["allow_role_variant"] == true; got != allow {
			t.Fatalf("allow=%v sent %v", allow, sent)
		}
	}
}
