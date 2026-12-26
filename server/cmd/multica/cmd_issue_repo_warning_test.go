package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIssueCreateRepoWarning(t *testing.T) {
	for _, tc := range []struct {
		name, description, resource string
		wantWarning                 bool
	}{
		{"unattached URL", "Work on https://github.com/example/video", "", true},
		{"unattached shorthand", "Repo `example/video`", "", true},
		{"attached elsewhere", "Fix https://github.com/example/video/issues/1", "https://github.com/Example/Video.git", false},
		{"no repo", "Fix an ordinary issue", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/projects":
					_ = json.NewEncoder(w).Encode(map[string]any{"projects": []any{map[string]any{"id": "p1"}}, "has_more": false})
				case "/api/projects/p1/resources":
					resources := []any{}
					if tc.resource != "" {
						resources = append(resources, map[string]any{"resource_type": "github_repo", "resource_ref": map[string]any{"url": tc.resource}})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"resources": resources})
				case "/api/issues":
					posted = true
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "i1", "title": "test"})
				default:
					t.Errorf("unexpected request: %s", r.URL)
				}
			}))
			defer srv.Close()
			t.Setenv("MULTICA_SERVER_URL", srv.URL)
			t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
			t.Setenv("MULTICA_TOKEN", "mul_test")
			for _, key := range []string{"MULTICA_TASK_ID", "MULTICA_AGENT_ID", "MULTICA_QUICK_CREATE_TASK_ID", "MULTICA_QUICK_CREATE_ATTACHMENT_IDS"} {
				t.Setenv(key, "")
			}
			cmd := newIssueCreateTestCmd()
			_ = cmd.Flags().Set("title", "test")
			_ = cmd.Flags().Set("description", tc.description)
			_ = cmd.Flags().Set("project", "")
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			if err := runIssueCreate(cmd, nil); err != nil {
				t.Fatal(err)
			}
			if !posted {
				t.Fatal("issue not created")
			}
			got := stderr.String()
			if warning := strings.Contains(got, "multica project create --title"); warning != tc.wantWarning {
				t.Fatalf("warning = %q, want warning %v", got, tc.wantWarning)
			}
			if tc.wantWarning && !strings.Contains(got, "--repo https://github.com/example/video") {
				t.Fatalf("missing repo command: %s", got)
			}
		})
	}
}
