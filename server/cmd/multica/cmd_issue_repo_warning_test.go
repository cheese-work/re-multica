package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIssueCreateRepoWarning(t *testing.T) {
	for _, tc := range []struct {
		name, description, resource string
		wantWarning                 bool
	}{
		{"unattached URL", "Work on https://github.com/example/video", "", true},
		{"unattached shorthand", "Repo `example/video`", "https://github.com/example/other", true},
		{"attached elsewhere", "Fix https://github.com/example/video/issues/1", "https://github.com/Example/Video.git", false},
		{"no repo", "Fix an ordinary issue", "", false},
		{"prose", "iOS and/or Android; CI/CD; 24/7; server/internal", "https://github.com/example/other", false},
		{"slow lookup", "https://github.com/example/video", "slow", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/projects":
					if tc.resource == "slow" {
						projects := make([]any, 30)
						for i := range projects {
							projects[i] = map[string]any{"id": "p1"}
						}
						_ = json.NewEncoder(w).Encode(map[string]any{"projects": projects})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"projects": []any{map[string]any{"id": "p1"}}, "has_more": false})
				case "/api/projects/p1/resources":
					if tc.resource == "slow" {
						select {
						case <-r.Context().Done():
							return
						case <-time.After(300 * time.Millisecond):
						}
					}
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
			if tc.resource == "slow" {
				t.Setenv("MULTICA_HTTP_TIMEOUT", "1s")
			}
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
			if tc.resource == "slow" {
				if !strings.Contains(got, "could not check") {
					t.Fatalf("missing advisory failure: %s", got)
				}
				return
			}
			if warning := strings.Contains(got, "multica project create --title"); warning != tc.wantWarning {
				t.Fatalf("warning = %q, want warning %v", got, tc.wantWarning)
			}
			if tc.wantWarning && !strings.Contains(got, "--repo https://github.com/example/video") {
				t.Fatalf("missing repo command: %s", got)
			}
		})
	}
}
