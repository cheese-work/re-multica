package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
						case <-time.After(10 * time.Second):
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

func TestIssueCreateRepoWarningLatency(t *testing.T) {
	for _, withEmpty := range []bool{false, true} {
		t.Run(fmt.Sprint("empty-projects-", withEmpty), func(t *testing.T) {
			var active, peak, calls atomic.Int32
			posted := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/projects":
					select {
					case <-r.Context().Done():
						return
					case <-time.After(100 * time.Millisecond):
					}
					projects := []any{}
					for i := 0; i < 30; i++ {
						projects = append(projects, map[string]any{"id": fmt.Sprintf("p%d", i), "resource_count": 1})
					}
					if withEmpty {
						projects = append(projects, map[string]any{"id": "empty", "resource_count": 0})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"projects": projects})
				case strings.HasSuffix(r.URL.Path, "/resources"):
					if strings.Contains(r.URL.Path, "/empty/") {
						t.Error("fetched empty project")
						http.NotFound(w, r)
						return
					}
					calls.Add(1)
					n := active.Add(1)
					defer active.Add(-1)
					for old := peak.Load(); n > old; old = peak.Load() {
						if peak.CompareAndSwap(old, n) {
							break
						}
					}
					select {
					case <-r.Context().Done():
						return
					case <-time.After(100 * time.Millisecond):
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"resources": []any{}})
				case r.URL.Path == "/api/issues":
					posted = true
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "i1", "title": "latency control"})
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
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
			_ = cmd.Flags().Set("title", "latency control")
			_ = cmd.Flags().Set("project", "")
			_ = cmd.Flags().Set("description", "https://github.com/example/unattached")
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			if err := runIssueCreate(cmd, nil); err != nil {
				t.Fatal(err)
			}
			if !posted || !strings.Contains(stderr.String(), "--repo https://github.com/example/unattached") {
				t.Fatalf("posted=%v warning=%q", posted, stderr.String())
			}
			if calls.Load() != 30 {
				t.Fatalf("resource requests=%d, want 30", calls.Load())
			}
			if peak.Load() > 5 {
				t.Fatalf("unbounded resource concurrency: %d", peak.Load())
			}
		})
	}
}
