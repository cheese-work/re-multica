package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRoleCLI(t *testing.T) {
	t.Setenv("MULTICA_SERVER_URL", "")
	t.Setenv("MULTICA_WORKSPACE_ID", "workspace-for-role-test")
	t.Setenv("MULTICA_TOKEN", "mat_role_cli_test")
	roleFile := filepath.Join(t.TempDir(), "release.json")
	if err := os.WriteFile(roleFile, []byte(`{"name":"Release approver","holder_ids":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	const rootPath = "/api/workspaces/workspace-for-role-test/roles"
	for _, tc := range []struct {
		args   []string
		method string
		path   string
		action string
	}{
		{[]string{"set", "release", roleFile}, http.MethodPut, rootPath + "/release", ""},
		{[]string{"list"}, http.MethodGet, rootPath, ""},
		{[]string{"resolve", "release", "approve"}, http.MethodGet, rootPath + "/release", "approve"},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != tc.path || r.URL.Query().Get("action") != tc.action {
					t.Errorf("unexpected role request: %s %s", r.Method, r.URL)
				}
				if tc.method == http.MethodPut {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["name"] != "Release approver" {
						t.Errorf("job role body: %v, %v", body, err)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"verified":true}`))
			}))
			defer server.Close()
			t.Setenv("MULTICA_SERVER_URL", server.URL)
			var out bytes.Buffer
			cmd := newRoleCommand()
			cmd.SetOut(&out)
			cmd.SetArgs(tc.args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			var result map[string]bool
			if err := json.Unmarshal(out.Bytes(), &result); err != nil || !result["verified"] {
				t.Fatalf("CLI output %q: %v", out.String(), err)
			}
		})
	}
}
